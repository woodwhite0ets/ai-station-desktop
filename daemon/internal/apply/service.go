package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ai-station-desktop/daemon/internal/execute"
	"ai-station-desktop/daemon/internal/fsutil"
	"ai-station-desktop/daemon/internal/stack"
)

// 本文件是契约 §2.1.1 的执行面：service 块 → systemd unit（或容器 / 不是服务）。
//
// 三条硬规则，每条都在下面有对应的代码：
//  1. unit 名一律规范化成 <unit>.service（两种写法不出两份输出）；
//  2. enable=true → 写完 unit 后 daemon-reload && enable --now；enable=false → 只写 unit + reload，
//     **不 enable 不启动**（不存在第三种解释）；
//  3. 已有 unit 内容不同 → **不覆盖**，报 409 式错误并给出差异（用户在别处维护的 unit 不是我们的）。

// unitDir 返回某个 manager 的 unit 目录（相对给定的 HOME）。
func unitDir(manager, home string) string {
	if manager == stack.ServiceSystemdSystem {
		return "/etc/systemd/system"
	}
	return filepath.Join(home, ".config", "systemd", "user")
}

// RenderUnit 生成 unit 内容。纯函数：dry-run 打的就是这份文本，真跑写的也是它。
//
// env 只写我们要设的键：PATH 用装配时的值替换占位符（契约 §2.1.1），其它键沿用配方里的
// 字面值（这些值不进 plan 输出）。
func RenderUnit(recipe *stack.Recipe, execPath string, args []string, pathEnv string) []byte {
	svc := recipe.Service
	var b strings.Builder
	fmt.Fprintf(&b, "# 由 ai-stationd stack apply 按配方 recipes/%s.json 的 service 块生成。\n", recipe.ID)
	b.WriteString("# 手改这个文件会在下次装配时被判成「与配方不一致」：要改就改配方。\n")
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", unitDescription(recipe.Title))
	b.WriteString("After=network-online.target\n")
	b.WriteString("Wants=network-online.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	execLine := quoteIfSpace(execPath)
	if len(args) > 0 {
		execLine += " " + strings.Join(args, " ")
	}
	fmt.Fprintf(&b, "ExecStart=%s\n", execLine)
	// PATH 必须显式写：user unit 不继承登录 shell 的 PATH（契约 §2.1.1）。
	keys := make([]string, 0, len(svc.Env))
	for k := range svc.Env {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		v := svc.Env[k]
		if v == stack.ServicePathPlaceholder {
			// 唯一允许的占位值：装配时的 PATH（契约 §2.1.1）。
			v = pathEnv
		}
		fmt.Fprintf(&b, "Environment=%q\n", k+"="+v)
	}
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=5s\n\n")
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return []byte(b.String())
}

// maskUnitEnvValues 把 unit 里 Environment= / EnvironmentFile= 的**值**换成 ***，
// 键名保留（`Environment="MAGPIE_WEB_KEY=***"`）。其余行原样——ExecStart、WorkingDirectory、
// [Unit] 段本来就是用户要看的东西。
//
// 只用于**打印/预览**：真写盘的 unit 是原文（那才是 systemd 要读的）。
// 契约 §2.1.1：env 的值在 plan 的任何输出里都不出现；`apply --dry-run` 打印 unit 全文时同样适用。
func maskUnitEnvValues(unit []byte) string {
	lines := strings.Split(string(unit), "\n")
	for i, line := range lines {
		lines[i] = maskUnitEnvLine(line)
	}
	return strings.Join(lines, "\n")
}

// maskUnitEnvLine 处理一行；不是 Environment= / EnvironmentFile= 的行原样返回。
func maskUnitEnvLine(line string) string {
	trimmed := strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(trimmed, "EnvironmentFile="):
		// 值是一个文件路径：路径本身也可能暴露凭据来源，统一打码。
		return "EnvironmentFile=***"
	case strings.HasPrefix(trimmed, "Environment="):
		return "Environment=" + maskEnvAssignments(strings.TrimPrefix(trimmed, "Environment="))
	}
	return line
}

// maskEnvAssignments 处理 `A=1 "B=2" C=3` 这种一串赋值：每个 token 保留键、值换 ***。
func maskEnvAssignments(s string) string {
	var out []string
	i := 0
	for i < len(s) {
		switch c := s[i]; {
		case c == ' ' || c == '\t':
			i++
		case c == '"':
			j := i + 1
			for j < len(s) && s[j] != '"' {
				j++
			}
			out = append(out, `"`+maskAssignment(s[i+1:j])+`"`)
			i = j + 1
			if i > len(s) {
				i = len(s)
			}
		default:
			j := i
			for j < len(s) && s[j] != ' ' && s[j] != '\t' {
				j++
			}
			out = append(out, maskAssignment(s[i:j]))
			i = j
		}
	}
	return strings.Join(out, " ")
}

// maskAssignment 把 `KEY=value` 的 value 换成 ***；没有 = 的整个 token 也打码。
func maskAssignment(a string) string {
	if k, _, ok := strings.Cut(a, "="); ok {
		return k + "=***"
	}
	return "***"
}

// looksLikeSecretKey 判断一个环境变量名看起来是不是凭据（用来把它的值加进打码表）。
func looksLikeSecretKey(name string) bool {
	up := strings.ToUpper(name)
	for _, marker := range []string{"KEY", "SECRET", "TOKEN", "PASSWORD", "PASSWD", "CREDENTIAL"} {
		if strings.Contains(up, marker) {
			return true
		}
	}
	return false
}

// unitDescription 去掉换行（unit 文件里 Description 只能占一行）。
func unitDescription(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if strings.TrimSpace(s) == "" {
		return "ai-station 装配的组件"
	}
	return s
}

// quoteIfSpace 给带空格的路径加引号（systemd 接受 "…" 形式）；普通路径原样返回。
func quoteIfSpace(p string) string {
	if strings.ContainsAny(p, " \t") {
		return strconv.Quote(p)
	}
	return p
}

func sortStrings(list []string) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j] < list[j-1]; j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}

// ensureService 是第三段：有 service 块时让组件真在跑。
func (r *runner) ensureService(ctx context.Context, recipe *stack.Recipe) error {
	svc := recipe.Service
	if svc == nil {
		r.printf("  service: 配方没有 service 块（kind=%s 不需要常驻）\n", recipe.Kind)
		return nil
	}
	if svc.Manager == stack.ServiceNone {
		r.printf("  service: manager=none，不靠服务管理器常驻\n")
		return nil
	}
	if svc.Manager == stack.ServiceSystemdSystem && os.Geteuid() != 0 {
		return errors.New("systemd-system 要写 /etc/systemd/system：需要 root（装配不替用户提权）")
	}

	args, err := r.renderArgs(svc)
	if err != nil {
		return err
	}
	execPath := r.det.Expand(svc.Exec)
	if !stack.IsAbsOrHomePath(svc.Exec) {
		return fmt.Errorf("service.exec 必须是绝对路径或 ~/ 开头：%s", svc.Exec)
	}
	unitName := svc.UnitName()
	unit := RenderUnit(recipe, execPath, args, r.pathEn)
	unitPath := filepath.Join(unitDir(svc.Manager, r.home), unitName)

	// 名字看起来是 secret 的 env 值也登记进打码表：万一将来哪条输出把它带出来，
	// 兜底的 redact() 会替我们兜住（契约 §2.1.1：env 的值在任何输出里都不出现）。
	for k, v := range svc.Env {
		if looksLikeSecretKey(k) && v != stack.ServicePathPlaceholder {
			r.rememberSecret(v)
		}
	}

	scope := "user"
	ctl := []string{"systemctl", "--user"}
	if svc.Manager == stack.ServiceSystemdSystem {
		scope = "system"
		ctl = []string{"systemctl"}
	}
	reload := append(append([]string{}, ctl...), "daemon-reload")
	enable := append(append([]string{}, ctl...), "enable", "--now", unitName)

	// 已有 unit：内容不同就不覆盖（我们在别处维护的 unit 不是我们的）。
	exists, same, err := r.unitStatus(unitPath, unit)
	if err != nil {
		return err
	}
	if exists && !same {
		cur, _ := os.ReadFile(unitPath)
		diff := diffText(cur, unit)
		if r.opt.DryRun {
			r.printf("  service: ⚠ %s 已存在且内容不同——真跑会拒绝覆盖（409）。差异：\n%s\n", unitPath, indent(diff))
			return nil
		}
		return fmt.Errorf("已有 unit 与配方不一致，不覆盖：%s\n%s\n想用配方这一份，先自己删掉它（或改成一致），再重跑", unitPath, indent(diff))
	}

	if !r.systemdReady(ctx, scope) {
		// 契约只说「systemd-user → 生成 unit」，没说本来就没有 systemd 时怎么办。
		// 这里的选择是**明确降级**：不写 unit，直接把配方里的 exec/args 后台拉起来，
		// 让 verify 能真验收；同时打印「不随开机自启」，不假装写好了 unit（见 PR 报告）。
		return r.degradedStart(ctx, recipe, execPath, args, svc, unitName)
	}

	steps := []step{}
	if !same {
		steps = append(steps, step{
			Title:  "写 unit " + unitName + "（" + unitPath + "）",
			Do:     func(ctx context.Context) error { return r.writeUnit(unitPath, unit) },
			Writes: []string{unitPath},
			// dry-run 会把 unit 全文打到终端（甚至被贴进 issue）：env 的值必须打码。
			Show: maskUnitEnvValues(unit),
		})
	} else {
		r.printf("  service: unit %s 已就位（内容一致，未改动）\n", unitName)
	}
	steps = append(steps, step{Title: "daemon-reload（" + scope + "）", Argv: reload})
	if svc.Enable {
		if r.unitActive(ctx, scope, unitName) {
			r.printf("  service: %s 已在运行（enable=true，不重复启动）\n", unitName)
		} else {
			steps = append(steps, step{Title: "enable --now " + unitName, Argv: enable})
		}
	} else {
		r.printf("  service: enable=false，只写 unit 不启动（用户自己决定什么时候起）\n")
	}
	return r.runSteps(ctx, recipe.ID+"/service", steps)
}

// renderArgs 把 args 里的唯一占位符 @LAN_ADDRESS@ 换成本机局域网地址。
func (r *runner) renderArgs(svc *stack.ServiceSpec) ([]string, error) {
	out := make([]string, 0, len(svc.Args))
	for _, a := range svc.Args {
		out = append(out, strings.ReplaceAll(a, stack.ServiceLANAddressPlaceholder, r.lanAddr))
	}
	return out, nil
}

func (r *runner) writeUnit(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return fsutil.WriteAtomically(path, content, 0o644)
}

// unitStatus 报告「unit 文件在不在」与「内容是否一致」。
func (r *runner) unitStatus(path string, want []byte) (exists, same bool, err error) {
	cur, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, string(cur) == string(want), nil
}

// systemdReady 判断这个 scope 的 systemd 能不能用（容器里通常没有）。
//
// 用 `show-environment` 探测：它不需要任何 unit 存在，只要到得了 manager 就退出 0；
// `is-system-running` 在 degraded 状态下也非 0，会误判成「没有 systemd」。
func (r *runner) systemdReady(ctx context.Context, scope string) bool {
	if r.sdReady != nil {
		return *r.sdReady
	}
	ready := false
	if _, err := r.det.LookPath("systemctl"); err == nil {
		argv := []string{"systemctl"}
		if scope == "user" {
			argv = append(argv, "--user")
		}
		argv = append(argv, "show-environment")
		res := execute.Run(ctx, r.opt.Runner, execute.Options{StepTimeout: 10 * time.Second}, argv)
		ready = res.OK()
	}
	r.sdReady = &ready
	if !ready {
		r.printf("  service: 本机没有可用的 systemd（%s）：降级处理\n", scope)
	}
	return ready
}

// unitActive 报告 unit 现在是不是 active（只在真跑时用一次只读查询）。
func (r *runner) unitActive(ctx context.Context, scope, unit string) bool {
	argv := []string{"systemctl"}
	if scope == "user" {
		argv = append(argv, "--user")
	}
	argv = append(argv, "is-active", unit)
	res := execute.Run(ctx, r.opt.Runner, execute.Options{StepTimeout: 10 * time.Second}, argv)
	return res.OK() && strings.TrimSpace(string(res.Output)) == "active"
}

// degradedStart 是没有 systemd 时的降级：直接把配方的 exec/args 拉起来。
//
// 代价写在输出里：不随开机自启、不在 systemctl 里、日志落在 state 目录；
// pid 记在 <state>/<unit>.pid，重跑时同 pid 活着就不重复起（幂等）。
func (r *runner) degradedStart(ctx context.Context, recipe *stack.Recipe, execPath string, args []string, svc *stack.ServiceSpec, unitName string) error {
	pidPath := filepath.Join(filepath.Dir(r.statePath), unitName+".pid")
	short := strings.TrimSuffix(unitName, ".service")
	if pid, ok := readPID(pidPath); ok {
		r.printf("  service: %s 已在运行（pid %d，上次降级启动）\n", short, pid)
		return nil
	}
	if !svc.Enable {
		r.printf("  service: enable=false，不写 unit 也不启动（本机没有 systemd）\n")
		return nil
	}
	if r.opt.DryRun {
		r.printf("  service: 将降级直接启动 %s %s（本机没有 systemd，不写 unit、不随开机自启）\n",
			execPath, strings.Join(args, " "))
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(pidPath), 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(filepath.Dir(pidPath), unitName+".log")
	start := r.startFn
	if start == nil {
		start = defaultStartDetached
	}
	pid, err := start(execPath, args, r.unitEnv(svc), logPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return err
	}
	r.res.Degraded = append(r.res.Degraded, unitName)
	r.printf("  service: ! 本机没有 systemd，已降级直接后台启动（pid %d，日志 %s）——不随开机自启\n", pid, logPath)
	r.audit(recipe.ID+"/service", "降级启动 "+unitName, []string{execPath}, 0, 0)
	return nil
}

// defaultStartDetached 是降级启动的进程拉起：新会话 + 输出落日志 + 不等它。
//
// 故意不用 CommandContext：这条进程要活过本次装配（ctx 结束时不该被杀）。
// 做成可注入的（runner.startFn）只为一件事——测试要能在不真的起进程的前提下验降级路径。
func defaultStartDetached(execPath string, args, env []string, logPath string) (int, error) {
	logFile, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() { _ = logFile.Close() }()
	cmd := exec.Command(execPath, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = logFile, logFile
	execute.DetachFromTerminal(cmd)
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("降级启动失败（%s）：%w", execPath, err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid, nil
}

// unitEnv 是子进程的环境：PATH 用装配时的值（user unit 不继承登录 shell 的 PATH 同理）。
func (r *runner) unitEnv(svc *stack.ServiceSpec) []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "PATH="+r.pathEn)
	for k, v := range svc.Env {
		if k == "PATH" {
			continue
		}
		if v == stack.ServicePathPlaceholder {
			v = r.pathEn
		}
		out = append(out, k+"="+v)
	}
	return out
}

func readPID(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return 0, false
	}
	if err := p.Signal(syscall.Signal(0)); err != nil {
		return 0, false
	}
	return pid, true
}

// diffText 给「已有 unit 与配方不一致」这件事一个能看懂的说法。
//
// unit 文件只有十几行，这里用最朴素的 LCS 行差分（不引依赖），输出前 60 行。
func diffText(oldB, newB []byte) string {
	a := strings.Split(strings.TrimRight(string(oldB), "\n"), "\n")
	b := strings.Split(strings.TrimRight(string(newB), "\n"), "\n")
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			out = append(out, " "+a[i])
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, "-"+a[i])
			i++
		default:
			out = append(out, "+"+b[j])
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, "-"+a[i])
	}
	for ; j < m; j++ {
		out = append(out, "+"+b[j])
	}
	if len(out) > 60 {
		out = append(out[:60], "…（还有更多差异，未全部显示）")
	}
	return strings.Join(out, "\n")
}
