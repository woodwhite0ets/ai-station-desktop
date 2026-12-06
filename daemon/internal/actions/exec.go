package actions

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ai-station-desktop/daemon/internal/execute"
	"ai-station-desktop/daemon/internal/settings"
)

// Runner 执行一条 argv（绝不经 shell）。执行内核在 internal/execute，
// 与 `stack apply` 共用同一份实现（进程组终止、预算、输出上限、审计行都在那边）。
type Runner = execute.Runner

// ExecRunner 是唯一的生产执行器（Setpgid + 超时杀整个进程组）。
func ExecRunner() Runner { return execute.NewRunner() }

// ExecRunnerWithGrace 与 ExecRunner 相同，只是宽限期可注入（测试用它把 5 秒压到毫秒）。
func ExecRunnerWithGrace(grace time.Duration) Runner { return execute.NewRunnerWithGrace(grace) }

// stepOptions 把 Service 上的预算翻成执行内核的选项。
func (s *Service) stepOptions() execute.Options {
	return execute.Options{StepTimeout: s.stepTimeout(), TotalTimeout: s.totalTimeout()}
}

// Service 是动作目录与执行面。所有状态都在内存里，同一时刻只允许一个动作。
type Service struct {
	// Env 是可注入的本机事实（PATH / 文件 / euid / 随机源），Cfg 字段由 Service 自己维护。
	Env      Env
	Runner   Runner
	Verifier Verifier
	// LogPath 是审计日志（<配置目录>/actions.log，0600）；空表示不写。
	LogPath string

	StepTimeout  time.Duration
	TotalTimeout time.Duration

	mu      sync.Mutex
	cfg     settings.Config
	running *Running
}

// New 装配动作服务；runner 为 nil 时用安全的 ExecRunner（绝不退化成 shell）。
func New(cfg settings.Config, verifier Verifier, runner Runner) *Service {
	if runner == nil {
		runner = ExecRunner()
	}
	return &Service{
		Runner:       runner,
		Verifier:     verifier,
		cfg:          cfg,
		StepTimeout:  MaxStepDuration,
		TotalTimeout: MaxTotalDuration,
	}
}

// SelfCheck 断言动作目录与体检对得上（红线 5）。启动时调用一次，失败就让进程起不来。
func (s *Service) SelfCheck() error {
	if s.Verifier == nil {
		return errors.New("没有接上体检器，无法校验动作目录")
	}
	return ValidateVerifyIDs(s.Verifier.CheckIDs())
}

// Catalog 返回 GET /api/actions：目录 + 当前在跑的那个动作。全程不产生子进程。
func (s *Service) Catalog() Response {
	env := s.envWithPrivilege()
	resp := Response{Actions: make([]Action, 0, len(Specs()))}

	s.mu.Lock()
	if s.running != nil {
		cur := *s.running
		resp.Running = &cur
	}
	s.mu.Unlock()

	var checks map[string]CheckSnapshot
	if s.Verifier != nil {
		checks = s.Verifier.Snapshots()
	}
	for _, sp := range Specs() {
		resp.Actions = append(resp.Actions, sp.view(env, checks))
	}
	return resp
}

// Run 执行一个动作。返回的 *Failure 表示「没能开始」（没有任何副作用），带 HTTP 状态码。
func (s *Service) Run(ctx context.Context, id string, src Source) (Result, error) {
	spec, ok := Lookup(id)
	if !ok {
		// 唯一的入口：枚举查表。查不到就是 404，绝不尝试解释调用方给的字符串。
		return Result{}, &Failure{
			Status:  http.StatusNotFound,
			Message: "没有这个动作：" + TruncateForMessage(id),
			Detail:  "动作 id 只认契约 §11 表格里的七个常量，不接受任何其它取值。",
		}
	}
	// 来源门：needsRoot（要管理员权限）与 localOnly（会把远程客户端自己锁在门外）
	// 都只接受本机请求。远程一律 403，且在这里就返回——runner 一次都不会被调用。
	if !src.Local() && (spec.NeedsRoot || spec.LocalOnly) {
		message := "需要管理员权限的动作只允许在本机触发"
		detail := src.Explain()
		if !spec.NeedsRoot {
			message = "这个动作只允许在本机触发"
			detail += "它会把监听地址改成回环，远程触发等于把远程客户端自己锁在门外。"
		}
		return Result{}, &Failure{Status: http.StatusForbidden, Message: message, Detail: detail}
	}
	env := s.envWithPrivilege()
	startedAt := env.Now()
	if !s.claim(spec.ID, startedAt) {
		return Result{}, &Failure{
			Status:  http.StatusConflict,
			Message: "已有动作在运行",
			Detail:  s.busyDetail(),
		}
	}
	defer s.release()

	res := Result{ID: spec.ID, StartedAt: startedAt.Format(time.RFC3339), Steps: []StepResult{}}

	plan := spec.Plan(env)
	if plan.Blocked != "" {
		return Result{}, &Failure{
			Status:  http.StatusConflict,
			Message: "动作现在不能执行：" + spec.ID,
			Detail:  plan.Blocked,
		}
	}

	// 总预算从「开始干活」那一刻算起：幂等探测也在这条预算里，
	// 免得「探测 30 秒 + 执行 300 秒」超过 http 层的写超时。
	runCtx, cancel := context.WithTimeout(ctx, s.totalTimeout())
	defer cancel()

	// 幂等：已经做好的事就明说「跳过」，不假装执行过（也不写审计）。
	skipReason := plan.SkipReason
	if !plan.Skip && spec.Precheck != nil {
		precheckCtx, cancelPrecheck := context.WithTimeout(runCtx, precheckTimeout)
		skipped, reason := spec.Precheck(precheckCtx, s.Runner)
		cancelPrecheck()
		if skipped {
			skipReason = reason
		}
	}
	if skipReason != "" {
		res.OK = true
		res.Skipped = true
		res.SkipReason = skipReason
		res.FinishedAt = env.Now().Format(time.RFC3339)
		res.Verify = s.cachedVerify(spec.VerifyCheckID)
		return res, nil
	}

	ok, msg := s.execute(runCtx, env, &res, plan.Steps)
	finishedAt := env.Now()

	res.OK = ok
	res.Error = msg
	res.FinishedAt = finishedAt.Format(time.RFC3339)
	if ok {
		// 成功后自动重跑对应体检：用户不用再点一次体检（契约 §11）。
		res.Verify = s.verifyAfter(spec, env)
	}
	s.audit(startedAt, spec.ID, src.Addr, ok, finishedAt.Sub(startedAt))
	return res, nil
}

// ---------- 执行 ----------

// execute 顺序跑完所有步骤；任一步失败就停下（后面的步骤不再跑），并把事实写回 res。
func (s *Service) execute(ctx context.Context, env Env, res *Result, steps []Step) (bool, string) {
	secret := ""
	var prepared *SudoRule
	for _, st := range steps {
		start := env.Now()
		out, stepSecret, stepPrepared, code, note, failed := s.runStep(ctx, env, st)
		entry := StepResult{
			Title:      st.Title,
			Argv:       argvOf(st),
			ExitCode:   code,
			DurationMs: env.Now().Sub(start).Milliseconds(),
		}
		limit := MaxOutputBytes
		suffix := ""
		if note != "" {
			suffix = note + "\n"
			limit -= len(suffix)
		}
		body, truncated := clampTail(out, limit)
		entry.Truncated = truncated
		entry.Output = strings.ToValidUTF8(string(body)+suffix, "")
		res.Steps = append(res.Steps, entry)
		if stepSecret != "" {
			secret = stepSecret
		}
		if stepPrepared != nil {
			prepared = stepPrepared
		}
		if failed {
			if note != "" {
				return false, note
			}
			if code != 0 {
				return false, "「" + st.Title + "」退出码 " + strconv.Itoa(code)
			}
			return false, "「" + st.Title + "」失败"
		}
	}
	// 只有整条动作成功才把一次性内容交出去（这两个动作都只有一个步骤）。
	res.Secret = secret
	res.Prepared = prepared
	return true, ""
}

// runStep 跑一步：Apply 是 daemon 自己的文件操作，否则是一条常量 argv 的子进程。
func (s *Service) runStep(ctx context.Context, env Env, st Step) (out []byte, secret string, prepared *SudoRule, code int, note string, failed bool) {
	if st.Apply != nil {
		applied, err := st.Apply(env)
		if err != nil {
			return []byte(applied.Output), "", nil, 1, "这一步失败：" + err.Error(), true
		}
		return []byte(applied.Output), applied.Secret, applied.Prepared, 0, "", false
	}
	res := execute.Run(ctx, s.Runner, s.stepOptions(), st.Argv)
	note, failed = res.Note(s.stepOptions())
	if failed && res.ExitCode != 0 && needsPrivilegeHelp(st.Argv, res.Output) {
		// sudo -n 失败的说明要能落地：原始 stderr 已经在 output 里，不吞。
		note += "；" + privilegeHelp
	}
	if !failed {
		return res.Output, "", nil, 0, "", false
	}
	return res.Output, "", nil, res.ExitCode, note, true
}

// privilegeHelp 是 sudo -n 失败时给用户的可执行文案（原始 stderr 已经留在 output 里，不吞）。
const privilegeHelp = "需要先装提权规则：动作 enable.privileged 会给你一条 sudo 命令与安装方式" +
	"（daemon 从不自己提权），装好这条规则再重跑"

// needsPrivilegeHelp 判断这条失败是不是「sudo 拿不到密码/没被授权」。
func needsPrivilegeHelp(argv []string, out []byte) bool {
	if len(argv) == 0 || argv[0] != "sudo" {
		return false
	}
	text := string(out)
	for _, marker := range []string{
		"a password is required",
		"a terminal is required",
		"no tty present",
		"not allowed to execute",
		"may not run sudo",
		"is not in the sudoers file",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// envWithPrivilege 把体检里 sudo-rule 的结论翻成提权状态，注入规划用的 Env。
func (s *Service) envWithPrivilege() Env {
	env := s.env()
	var ck CheckSnapshot
	found := false
	if s.Verifier != nil {
		ck, found = s.Verifier.Snapshots()["sudo-rule"]
	}
	env.Privilege = privilegeOf(env.Geteuid(), ck, found)
	return env
}

func argvOf(st Step) []string {
	if len(st.Argv) == 0 {
		return []string{}
	}
	return fixture(st.Argv...)
}

// ---------- 体检回填 ----------

func (s *Service) cachedVerify(checkID string) *Verify {
	if s.Verifier == nil {
		return nil
	}
	ck, ok := s.Verifier.Snapshots()[checkID]
	if !ok {
		return nil
	}
	return &Verify{CheckID: ck.ID, Status: ck.Status, Detail: ck.Detail}
}

// verifyAfter 强制重探一条检查。改过配置的动作按「磁盘上的新配置」跑，
// 因为 daemon 自己还没重启（契约 §11：verify 回答「我改对了吗」，/api/doctor 回答「现在什么状态」）。
func (s *Service) verifyAfter(spec Spec, env Env) *Verify {
	if s.Verifier == nil {
		return nil
	}
	var override *settings.Config
	if spec.WritesConfig {
		next, err := settings.Load(env.Cfg.Path)
		if err != nil {
			return &Verify{
				CheckID: spec.VerifyCheckID,
				Status:  "unknown",
				Detail:  "配置文件已写盘，但重新读取失败（" + err.Error() + "），重启 daemon 后再体检",
			}
		}
		override = &next
		// 目录里的规划也用新配置：刚写进去的 token / addr 不该再显示「还没有」。
		s.mu.Lock()
		s.cfg = next
		s.mu.Unlock()
	}
	ck, ok := s.Verifier.Recheck(spec.VerifyCheckID, override)
	if !ok {
		return &Verify{CheckID: spec.VerifyCheckID, Status: "unknown", Detail: "体检里查不到这条检查，无法回填结论"}
	}
	detail := ck.Detail
	if spec.RequiresRestart {
		detail += "（配置文件已写盘，daemon 重启后生效）"
	}
	return &Verify{CheckID: ck.ID, Status: ck.Status, Detail: detail}
}

// ---------- 并发 ----------

func (s *Service) claim(id string, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running != nil {
		return false
	}
	s.running = &Running{ID: id, StartedAt: at.Format(time.RFC3339)}
	return true
}

func (s *Service) release() {
	s.mu.Lock()
	s.running = nil
	s.mu.Unlock()
}

func (s *Service) busyDetail() string {
	s.mu.Lock()
	cur := s.running
	s.mu.Unlock()
	if cur == nil {
		return "同一时刻只允许一个动作在跑，请稍后重试。"
	}
	return "「" + cur.ID + "」从 " + cur.StartedAt + " 开始还在跑：同一时刻只允许一个动作，等它结束后再试。"
}

func (s *Service) env() Env {
	s.mu.Lock()
	cfg := s.cfg
	passed := s.Env
	s.mu.Unlock()
	passed.Cfg = cfg
	return passed.withDefaults()
}

func (s *Service) stepTimeout() time.Duration {
	if s.StepTimeout > 0 {
		return s.StepTimeout
	}
	return MaxStepDuration
}

func (s *Service) totalTimeout() time.Duration {
	if s.TotalTimeout > 0 {
		return s.TotalTimeout
	}
	return MaxTotalDuration
}

// ---------- 审计 ----------

// audit 追加一行：时间 \t id \t 来源 \t ok \t 耗时。
// 绝不记录命令输出，也绝不记录 token（配置里属于敏感信息）。
func (s *Service) audit(at time.Time, id, source string, ok bool, d time.Duration) {
	if strings.TrimSpace(s.LogPath) == "" {
		return
	}
	if err := execute.AppendAudit(s.LogPath, at, id, source, strconv.FormatBool(ok), d.Round(time.Millisecond).String()); err != nil {
		log.Printf("写动作审计日志失败: %v", err)
	}
}

// TruncateForMessage 只用于错误文本：调用方给的 id 不能把日志/响应撑爆。
func TruncateForMessage(s string) string {
	const max = 64
	if len(s) <= max {
		return s
	}
	return s[:max] + "…（已截断）"
}

// ---------- 输出上限 ----------

// tailBuffer / newTailBuffer / clampTail 的实现都在 internal/execute：
// 「每步输出只留尾部 8 KiB」是执行内核的一部分，装配也用它。
type tailBuffer = execute.TailBuffer

func newTailBuffer(limit int) *tailBuffer { return execute.NewTailBuffer(limit) }

func clampTail(b []byte, limit int) ([]byte, bool) { return execute.ClampTail(b, limit) }
