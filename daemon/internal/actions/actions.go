// Package actions 实现 POST /api/actions/{id}/run 与 GET /api/actions：
// 「这台工作站还差什么」可以由一次点击补上，但执行面必须被收成一个有限集合。
//
// 红线（契约 §11，违反即打回）：
//   - argv 全部编译进二进制；调用方唯一能传的是 URL 里的动作 id，只做枚举查表；
//   - 不走 shell：只用 exec.CommandContext(name, args...)；
//   - 需要 root 的动作只接受本机回环来源；
//   - 同一时刻只有一个动作在跑，总预算 300 秒、单步 120 秒、每步只留尾部 8 KiB；
//   - 每个动作的 verifyCheckId 必须在体检（internal/doctor）的检查里，启动即断言。
//
// 提权：daemon **从不自己提权**。需要 root 的动作在非 root 进程里走
// `sudo -n -- <固定 argv>`；能不能走取决于用户是否装了一次性授权的那份
// sudoers 片段（动作 enable.privileged 只生成内容，绝不写 /etc/sudoers.d）。
//
// 本包不做任何「调用方影响命令」的事：请求体只允许 {"confirm": true}，
// 它甚至不会进入规划函数——规划函数只读本机事实（PATH / 配置文件 / os-release）。
package actions

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ai-station-desktop/daemon/internal/execute"
	"ai-station-desktop/daemon/internal/settings"
)

// 执行面的硬上限（契约 §11）。
//
// 预算关系：MaxTotalDuration 必须大于「各步之和 + 余量」。install.* 是两步
// （apt-get update + apt-get install），两步各 120 秒最坏 240 秒，所以总预算 300 秒；
// 反过来（总时长 120 秒、单步 90 秒）会让慢镜像下第二步必然被总时长掐断。
const (
	MaxTotalDuration = 300 * time.Second
	MaxStepDuration  = 120 * time.Second
	// 每步输出上限与宽限期的**唯一真源**在 internal/execute（装配也用同一份）。
	MaxOutputBytes = execute.MaxOutputBytes
)

// KillGrace 是超时后 SIGTERM → SIGKILL 之间的宽限期：先让 apt/dpkg 自己收尾，
// 宽限期结束后整组 SIGKILL，绝不留下持锁的孤儿进程。
const KillGrace = execute.KillGrace

// 动作分组：与前端的分组标题一致。
const (
	GroupDeps   = "deps"
	GroupConfig = "config"
)

// When 描述 available 如何由体检结论推导（契约 §11「可用性推导」）。
type When string

const (
	// WhenMissing：体检说这项还没做好（warn / fail）才需要跑——装依赖、改配置。
	WhenMissing When = "check-missing"
	// WhenPresent：体检说这项能力具备（ok）才跑得动——注册 systemd 单元属于这一类，
	// 它消费的是「有没有 systemd」这个前提，而不是「已经做好了」。
	WhenPresent When = "check-present"
	// WhenNotOK：只要体检不是 ok 就有意义——生成提权规则属于这一类：
	// 没装（skip）要生成，装得不对/更宽（warn）也要重新生成，已是 ok 就不用。
	WhenNotOK When = "check-not-ok"
)

// Applied 是一步「daemon 自己做的事」的结果。
//
// Secret 只在必要的那一步填（目前只有 set.token）：它会进本次响应的顶层
// secret 字段，给用户看一次；绝不进 steps[].output、审计日志、verify 或后续接口。
type Applied struct {
	Output string
	Secret string
	// Prepared 只在 enable.privileged 那一步填：准备就绪的 sudoers 片段，交给用户自己安装。
	Prepared *SudoRule
}

// Step 是计划里的一步。
//
// 有 argv 就是一条子进程（argv 全是常量）；Argv 为空且 Apply 非空，
// 表示这一步由 daemon 自己完成（写配置文件），不产生任何子进程。
type Step struct {
	Title string
	Argv  []string
	Apply func(Env) (Applied, error)
}

// Plan 是一个动作「此刻在这台机器上」的计划。全程只读，不产生子进程。
type Plan struct {
	Steps      []Step
	Skip       bool
	SkipReason string
	// Blocked 非空表示这台机器现在不该跑它（认不出发行版、进程没有权限…），内容是给人看的中文。
	Blocked string
}

// Spec 是动作目录里的一项。七个动作的 Spec 全部编译在二进制里。
type Spec struct {
	ID        string
	Title     string
	Summary   string
	Group     string
	NeedsRoot bool
	// LocalOnly：不改权限、但只接受本机来源（set.listen-loopback 会把监听地址
	// 改成回环，远程触发等于把远程客户端自己锁在门外）。
	LocalOnly       bool
	Undoable        bool
	RequiresRestart bool
	// WritesConfig：执行会改 config.json → 执行后按磁盘上的新配置重跑体检（重启后才生效）。
	WritesConfig  bool
	DependsOn     []string
	VerifyCheckID string
	AvailableWhen When
	// Plan 只读本机事实，绝不产生子进程（GET /api/actions 会为每一项调用它）。
	Plan func(Env) Plan
	// Precheck 只在 POST 时跑：用常量参数的只读查询判断「其实不用做」。
	Precheck func(ctx context.Context, run Runner) (skipped bool, reason string)
}

// Env 是规划时能读到的本机事实。全部可注入，测试不碰真实系统。
type Env struct {
	Cfg      settings.Config
	LookPath func(string) (string, error)
	ReadFile func(string) ([]byte, error)
	Stat     func(string) (os.FileInfo, error)
	Geteuid  func() int
	Getenv   func(string) string
	// LookupUser 返回运行 daemon 的那个用户（单元文件里的 User/Group/UID/HOME）
	// 与它的**主组名**（不是用户名：主组名不等于用户名的机器上会起不来）。
	LookupUser func() (name, uid, home, group string, err error)
	// Executable 返回当前二进制的真实路径（单元文件的 ExecStart 用它，不硬编码）。
	Executable func() (string, error)
	// Hostname 是 sudoers 片段里主机字段的值（写本机主机名，不写 ALL）。
	Hostname func() (string, error)
	// Lstat / EvalSymlinks 用于「这个路径能不能进 root 免密规则」的所有权校验。
	Lstat        func(string) (os.FileInfo, error)
	EvalSymlinks func(string) (string, error)
	Rand         io.Reader
	Now          func() time.Time
	// UnitPath 是 enable.autostart 写的单元文件；生产是固定路径，测试可换。
	UnitPath string
	// Privilege 是这次调用的提权状态（root / rule / none），由 Service 从体检推导后注入；
	// 直接调用 Plan 的测试可以留空（= 按 none 处理）。
	Privilege Privilege
}

// withDefaults 补齐生产实现（测试只覆盖关心的那几个）。
func (e Env) withDefaults() Env {
	if e.LookPath == nil {
		e.LookPath = defaultLookPath
	}
	if e.ReadFile == nil {
		e.ReadFile = os.ReadFile
	}
	if e.Stat == nil {
		e.Stat = os.Stat
	}
	if e.Geteuid == nil {
		e.Geteuid = os.Geteuid
	}
	if e.Getenv == nil {
		e.Getenv = os.Getenv
	}
	if e.LookupUser == nil {
		e.LookupUser = defaultLookupUser
	}
	if e.Executable == nil {
		e.Executable = defaultExecutable
	}
	if e.Hostname == nil {
		e.Hostname = os.Hostname
	}
	if e.Lstat == nil {
		e.Lstat = os.Lstat
	}
	if e.EvalSymlinks == nil {
		e.EvalSymlinks = filepath.EvalSymlinks
	}
	if e.Rand == nil {
		e.Rand = defaultRand
	}
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.UnitPath == "" {
		e.UnitPath = defaultUnitPath
	}
	return e
}

// Action 是 GET /api/actions 里的一项。
type Action struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Summary         string   `json:"summary"`
	Group           string   `json:"group"`
	NeedsRoot       bool     `json:"needsRoot"`
	Undoable        bool     `json:"undoable"`
	RequiresRestart bool     `json:"requiresRestart"`
	DependsOn       []string `json:"dependsOn"`
	VerifyCheckID   string   `json:"verifyCheckId"`
	Available       bool     `json:"available"`
	BlockedReason   string   `json:"blockedReason"`
	// Privilege 只对 needsRoot 的动作出现，把「凭什么能提权」说清楚：
	// root（进程本身是 root）/ rule（提权规则已装）/ none（没有规则）。
	Privilege *PrivilegeView `json:"privilege,omitempty"`
}

// Running 是正在跑的那个动作；前端据此禁用所有按钮。
type Running struct {
	ID        string `json:"id"`
	StartedAt string `json:"startedAt"`
}

// Response 是 GET /api/actions 的响应体。
type Response struct {
	Running *Running `json:"running"`
	Actions []Action `json:"actions"`
}

// Result 的 secret 字段口径见契约 §11：只在 set.token 成功时出现一次。
//
// StepResult 是一步的执行事实。
type StepResult struct {
	Title      string   `json:"title"`
	Argv       []string `json:"argv"`
	ExitCode   int      `json:"exitCode"`
	DurationMs int64    `json:"durationMs"`
	Output     string   `json:"output"`
	Truncated  bool     `json:"truncated"`
}

// Verify 是执行后自动重跑的体检结论（契约 §11：用户不用再点一次体检）。
type Verify struct {
	CheckID string `json:"checkId"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
}

// Result 是 POST /api/actions/{id}/run 的响应体。
type Result struct {
	ID         string       `json:"id"`
	OK         bool         `json:"ok"`
	Skipped    bool         `json:"skipped"`
	SkipReason string       `json:"skipReason,omitempty"`
	StartedAt  string       `json:"startedAt"`
	FinishedAt string       `json:"finishedAt"`
	Steps      []StepResult `json:"steps"`
	Verify     *Verify      `json:"verify,omitempty"`
	Error      string       `json:"error,omitempty"`
	// Secret 只在 set.token 成功时出现一次（明文 token），界面应提示「只显示这一次」。
	// 不进审计、不进 steps[].output、不进 verify、后续任何接口都不再返回。
	Secret string `json:"secret,omitempty"`
	// Prepared 只在 enable.privileged 成功时出现：准备就绪的 sudoers 片段 + 安装/收回命令。
	// 它不会被自动安装，也不会被写盘。
	Prepared *SudoRule `json:"prepared,omitempty"`
}

// Failure 描述一次「没能开始」的请求：Status 直接给 HTTP 状态码，Message/Detail 都是人话。
type Failure struct {
	Status  int
	Message string
	Detail  string
}

func (f *Failure) Error() string { return f.Message }

// CheckSnapshot 是一条体检结论（doctor.Check 的子集），动作目录据此推导 available。
type CheckSnapshot struct {
	ID     string
	Title  string
	Status string // ok / warn / fail / skip
	Detail string
	// Code 是给程序看的细分结论（目前只有 sudo-rule 用：installed / wider / stale / missing）。
	Code string
}

// Verifier 是动作目录需要的体检能力。
type Verifier interface {
	// Snapshots 返回当前（缓存）结论，目录接口用；绝不为这一项触发子进程。
	Snapshots() map[string]CheckSnapshot
	// CheckIDs 返回体检的全部 check id；启动断言用（红线 5）。
	CheckIDs() []string
	// Recheck 强制重探一条；cfg 非 nil 时按这份配置跑（刚写盘、daemon 还没重启）。
	Recheck(id string, cfg *settings.Config) (CheckSnapshot, bool)
}

// 提权状态（契约 §11）：四种取值就是 GET /api/actions 里 privilege.mode 的全部可能。
const (
	PrivilegeRoot      = "root"      // 进程本身就是 root
	PrivilegeInstalled = "installed" // 用户装了一次性提权规则，且与当前生成一致
	PrivilegeWider     = "wider"     // 这台机器的用户本来就能免密跑更多东西（例如 NOPASSWD: ALL）
	PrivilegeMissing   = "missing"   // 没有可用的规则，只能给出命令
)

// Privilege 是「凭什么能提权」的结论。
type Privilege struct {
	Mode   string
	Status string // 体检 sudo-rule 的 status
	Code   string // 体检 sudo-rule 的 code（installed / wider / stale / missing）
	Detail string
}

// PrivilegeView 是 GET /api/actions 里暴露的那一份。
type PrivilegeView struct {
	Mode   string `json:"mode"`
	Detail string `json:"detail"`
}

// privilegeOf 从「进程 euid + 体检 sudo-rule 结论」推导提权状态。
//
// 四态分开是有原因的：「规则已装」和「你本来就有整机免密 root」是两件完全不同的事，
// 后者并不需要这份最小规则（它不增加任何限制），界面上必须说清楚。
func privilegeOf(euid int, ck CheckSnapshot, found bool) Privilege {
	if euid == 0 {
		return Privilege{Mode: PrivilegeRoot, Status: "ok", Code: "installed",
			Detail: "daemon 本身以 root 运行，直接执行，不需要提权规则"}
	}
	if !found {
		return Privilege{Mode: PrivilegeMissing,
			Detail: "体检里没有 sudo-rule 这一项，无法判断提权规则是否可用"}
	}
	switch ck.Code {
	case "installed":
		return Privilege{Mode: PrivilegeInstalled, Status: ck.Status, Code: ck.Code, Detail: ck.Detail}
	case "wider":
		return Privilege{Mode: PrivilegeWider, Status: ck.Status, Code: ck.Code,
			Detail: "这台机器的用户本来就能免密执行任意命令（sudo -n -l 里有 NOPASSWD: ALL 或更宽的免密条目）：" +
				"本功能的最小规则不会增加任何限制，可以跳过。体检原文：" + ck.Detail}
	default: // stale / missing / 空 code
		if ck.Status == "ok" {
			return Privilege{Mode: PrivilegeInstalled, Status: ck.Status, Code: ck.Code, Detail: ck.Detail}
		}
		return Privilege{Mode: PrivilegeMissing, Status: ck.Status, Code: ck.Code, Detail: ck.Detail}
	}
}

// Source 是一次请求的来源。
type Source struct {
	// Addr 是 r.RemoteAddr。
	Addr string
	// Proxied 非空表示**带了**反向代理头。判据只看「有没有这个头」，不看值：
	// 代理转发进来时来源永远是回环，不能证明是本机操作，因此按「远程」处理（红线 3）。
	Proxied string
}

// Local 表示这次请求真的来自本机。
//
// 空来源按「不是本机」处理：宁可挡住也不要在拿不到 RemoteAddr 时放行。
func (s Source) Local() bool {
	if strings.TrimSpace(s.Proxied) != "" {
		return false
	}
	addr := strings.TrimSpace(s.Addr)
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return isLoopbackHost(host)
}

// Explain 解释为什么不是本机请求。
func (s Source) Explain() string {
	if p := strings.TrimSpace(s.Proxied); p != "" {
		return "请求经过反向代理（" + p + "）：代理转发进来时来源永远是回环地址，无法证明是本机操作，因此一律拒绝。请在工作站本机直接打开界面，或在终端里手动执行。"
	}
	addr := s.Addr
	if addr == "" {
		addr = "未知来源"
	}
	return "来源 " + addr + " 不是回环地址：会修改系统的动作只接受本机（127.0.0.1 / ::1）请求。请在工作站本机操作。"
}

// Specs 返回动作目录：v1 就这七个，id 固定（契约 §11 的表格）。
func Specs() []Spec {
	return []Spec{
		{
			ID: "install.curl", Title: "安装 curl", Group: GroupDeps,
			Summary:       "没有 curl 也没有 wget 时，装包与下载都无从下手",
			NeedsRoot:     true,
			DependsOn:     []string{},
			VerifyCheckID: "curl", AvailableWhen: WhenMissing,
			Plan: installPlan("curl", "curl"),
		},
		{
			ID: "install.node", Title: "安装 Node.js", Group: GroupDeps,
			Summary:       "大多数 AI agent CLI 靠 npm 分发，装完这条才能继续装 agent",
			NeedsRoot:     true,
			DependsOn:     []string{},
			VerifyCheckID: "node", AvailableWhen: WhenMissing,
			Plan: installPlan("node", "nodejs", "npm"),
		},
		{
			ID: "install.git", Title: "安装 git", Group: GroupDeps,
			Summary:       "agent 拉仓库、看 diff 都依赖它",
			NeedsRoot:     true,
			DependsOn:     []string{},
			VerifyCheckID: "git", AvailableWhen: WhenMissing,
			Plan: installPlan("git", "git"),
		},
		{
			ID: "set.token", Title: "生成访问令牌", Group: GroupConfig,
			Summary:         "跨机访问必需；生成后写进 config.json，重启 daemon 后生效",
			RequiresRestart: true, WritesConfig: true,
			DependsOn:     []string{},
			VerifyCheckID: "token", AvailableWhen: WhenMissing,
			Plan: tokenPlan,
		},
		{
			ID: "set.listen-loopback", Title: "改回只监听本机", Group: GroupConfig,
			Summary:         "监听所有网卡又没有前置反代时，同网段任何人都能连进来",
			LocalOnly:       true,
			RequiresRestart: true, WritesConfig: true,
			DependsOn:     []string{},
			VerifyCheckID: "listen-addr", AvailableWhen: WhenMissing,
			Plan: listenPlan,
		},
		{
			ID: "enable.autostart", Title: "注册开机自启", Group: GroupConfig,
			Summary:       "把 daemon 装成 systemd 服务，机器重启后自动拉起",
			NeedsRoot:     true,
			DependsOn:     []string{},
			VerifyCheckID: "systemd", AvailableWhen: WhenPresent,
			Plan:     autostartPlan,
			Precheck: autostartPrecheck,
		},
		{
			ID: "enable.privileged", Title: "生成提权规则", Group: GroupConfig,
			Summary: "生成一份精确的 sudoers 片段：用户 sudo 装一次之后，装包与开机自启才能真正一键" +
				"（daemon 从不自己提权，只请求这一次授权）",
			// 它只生成内容、不改系统；但内容与授权相关，只让本机触发。
			LocalOnly:     true,
			DependsOn:     []string{},
			VerifyCheckID: "sudo-rule", AvailableWhen: WhenNotOK,
			Plan: privilegedPlan,
		},
	}
}

// Lookup 是唯一的「id → 动作」路径：枚举查表，查不到就是查不到。
func Lookup(id string) (Spec, bool) {
	for _, sp := range Specs() {
		if sp.ID == id {
			return sp, true
		}
	}
	return Spec{}, false
}

// Known 表示这个 id 是否在目录里。
func Known(id string) bool {
	_, ok := Lookup(id)
	return ok
}

// ValidateVerifyIDs 断言每个动作的 verifyCheckId 都落在体检的 id 集合里（红线 5）。
// 返回的错误直接给人看，启动时就该让进程起不来。
func ValidateVerifyIDs(known []string) error {
	if len(known) == 0 {
		return fmt.Errorf("体检一条检查都没有，无法校验动作目录")
	}
	set := make(map[string]bool, len(known))
	for _, id := range known {
		set[id] = true
	}
	missing := make([]string, 0, 2)
	for _, sp := range Specs() {
		if !set[sp.VerifyCheckID] {
			missing = append(missing, sp.ID+" → "+sp.VerifyCheckID)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("动作引用了体检里没有的检查：%s；动作目录必须有一条体检依据才能上线",
			strings.Join(missing, "、"))
	}
	return nil
}

// view 把 Spec + 本机事实 + 体检结论收成 GET /api/actions 里的一项。
func (sp Spec) view(env Env, checks map[string]CheckSnapshot) Action {
	env = env.withDefaults()
	a := Action{
		ID: sp.ID, Title: sp.Title, Summary: sp.Summary, Group: sp.Group,
		NeedsRoot: sp.NeedsRoot, Undoable: sp.Undoable, RequiresRestart: sp.RequiresRestart,
		DependsOn: sp.DependsOn, VerifyCheckID: sp.VerifyCheckID, Available: true,
	}
	if a.DependsOn == nil {
		a.DependsOn = []string{}
	}

	// 提权状态：root / rule / none，三种都要能区分（契约 §11）。
	sudoCK, hasSudo := checks["sudo-rule"]
	env.Privilege = privilegeOf(env.Geteuid(), sudoCK, hasSudo)
	if sp.NeedsRoot {
		a.Privilege = &PrivilegeView{Mode: env.Privilege.Mode, Detail: env.Privilege.Detail}
	}

	plan := sp.Plan(env)
	switch {
	case plan.Blocked != "":
		a.Available, a.BlockedReason = false, plan.Blocked
	case plan.Skip:
		a.Available, a.BlockedReason = false, plan.SkipReason
	case sp.NeedsRoot && env.Privilege.Mode == PrivilegeMissing:
		// 没有提权通道就别让按钮亮起来：daemon 从不自己提权。
		a.Available = false
		a.BlockedReason = "没有可用的提权规则（" + env.Privilege.Detail + "）：动作 enable.privileged 会给你一条 sudo 命令，装好之后这条才能一键执行"
	default:
		ck, ok := checks[sp.VerifyCheckID]
		switch {
		case !ok:
			a.Available = false
			a.BlockedReason = "体检里没有这条检查（" + sp.VerifyCheckID + "），无法判断要不要跑"
		case sp.AvailableWhen == WhenPresent:
			if ck.Status != "ok" {
				a.Available = false
				a.BlockedReason = "体检显示「" + ck.Title + "」不满足：" + ck.Detail
			}
		case sp.AvailableWhen == WhenNotOK:
			if ck.Status == "ok" {
				a.Available = false
				a.BlockedReason = "体检显示已经就绪，不用再生成：" + ck.Detail
			}
		default:
			switch ck.Status {
			case "ok":
				a.Available = false
				a.BlockedReason = "已经是 ok，不用再跑：" + ck.Detail
			case "skip":
				a.Available = false
				a.BlockedReason = "体检里这项在本机不适用：" + ck.Detail
			}
		}
	}
	// needsRoot 的动作：blockedReason 里也带上「凭什么能提权」，root / 已装规则 / 没装规则
	// 三种状态一眼可辨（available 时看 privilege 字段）。
	if sp.NeedsRoot && !a.Available && a.BlockedReason != "" {
		a.BlockedReason += privilegeSuffix(env.Privilege.Mode)
	}
	return a
}

func privilegeSuffix(mode string) string {
	switch mode {
	case PrivilegeRoot:
		return "；提权状态：进程本身是 root"
	case PrivilegeInstalled:
		return "；提权状态：已装提权规则（sudo -n）"
	case PrivilegeWider:
		return "；提权状态：本机本来就有更宽的免密权限（sudo -n 可用，不需要这份最小规则）"
	default:
		return "；提权状态：未装提权规则（见动作 enable.privileged）"
	}
}
