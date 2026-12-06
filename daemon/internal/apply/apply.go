// Package apply 是装配的**执行面**（M6）：真的把链路装起来。
//
// 它与 package stack 的分工是硬的：stack 只算计划、只探测、只出数据（`plan` / `status`
// / HTTP 面都读它）；apply 才动系统。执行内核不在这里——子进程、进程组终止、预算、
// 输出上限、审计行格式全在 internal/execute，与 `POST /api/actions/*` 共用同一份实现。
//
// 契约（docs/STACK-CONTRACT.md）：
//   - §2.1.1 service 块：unit 规范化、enable 语义、exec 必须是装出来的那个文件、
//     env.PATH 用装配时的 PATH 替换、args 只允许 @LAN_ADDRESS@ 一种占位符；
//   - §2.3 installer 枚举（v1 五种），没有 shell 字符串；
//   - §2.4 「命令返回 0」不算完成，verify 过了才算；
//   - §2.6 agents 配置族：只改 set 点名的键、写前备份、幂等、解析失败停手、
//     key 只从 ~/.config/magpie/caller-keys.json 读且必须是当前用户 0600；
//   - §4 安全边界：不走 shell、root 按需拿、凭据不落日志；
//   - §4.6 幂等 + 可续跑：每步先 detect，在位就跳过。
//
// 契约没写清、这里必须做出选择的地方，一律在本文件的注释里写明理由，并在
// PR 报告里单列一段（不自己发明规则，也不假装契约已经覆盖）。
package apply

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ai-station-desktop/daemon/internal/agents"
	"ai-station-desktop/daemon/internal/execute"
	"ai-station-desktop/daemon/internal/stack"
)

// ErrCancelled 表示 tty 下用户确认了「不继续」。
//
// 退出码走 1（「没有装成」），不走 0：0 的意思是「全部成功」，而这个什么都没做。
var ErrCancelled = errors.New("用户取消了装配")

// UsageError 表示用法或配方错误（退出码 2，与 `stack status` 一致）。
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

func usagef(format string, args ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, args...)}
}

// 装配的执行预算。
//
// 为什么与 actions 的 300s/120s 不同：装配里有一条 178 MB 的下载（orca server tarball），
// 慢镜像上 120 秒必然不够；而单步预算的作用是「别无声挂住」，所以给到 10 分钟。
// 总预算 30 分钟：三个组件 + 每个组件最多四五步，仍在「人去喝杯咖啡」的量级内。
const (
	ApplyStepTimeout  = 600 * time.Second
	ApplyTotalTimeout = 30 * time.Minute

	// verifyWaitTimeout 是「服务刚起来」的等待窗口：`systemctl --user enable --now`
	// 返回时进程往往还没监听端口。窗口内必须全绿，超时才算失败——判据一点没放宽。
	verifyWaitTimeout = 90 * time.Second
)

// Options 是一次装配的全部输入。依赖全部可注入，测试不碰真实系统。
type Options struct {
	Stack   string
	Recipes []string
	Agents  []string
	Only    []string
	DryRun  bool
	Yes     bool
	// IsTTY 是「人在终端前面」：没有 --yes 且不是 tty 时直接退出 2（契约 §3 / 任务书）。
	IsTTY bool

	Out io.Writer
	Err io.Writer

	// Home / PathEnv / LANAddr 是本机事实。空则现取（HOME、os.Getenv("PATH")、探测局域网地址）。
	Home    string
	PathEnv string
	LANAddr string
	// ManifestPath 是服务清单（契约 §5/§9）。空则按 settings 的默认路径算。
	ManifestPath string
	// StateDir 默认 ~/.local/state/ai-station。
	StateDir string

	Detector *stack.Detector
	Runner   execute.Runner
	Budget   execute.Options
	// Ask 是 tty 下的确认口（nil 时用「读一行 stdin」）。返回 false = 用户不继续。
	Ask func(prompt string) bool

	// Now 只用于时间戳（状态文件、备份文件名、审计行）。
	Now func() time.Time
	// Fetch 是下载器（测试注入；生产是带超时/重试的 net/http）。
	Fetch func(ctx context.Context, url string) ([]byte, error)
}

// ComponentResult 是一个组件的结局。
type ComponentResult struct {
	ID     string `json:"id"`
	Status string `json:"status"` // 已在位 / 已安装 / 人工 / 失败 / 跳过
	Detail string `json:"detail,omitempty"`
}

// Result 是一次装配的结论。Failed 非空表示有失败（退出码 1）。
type Result struct {
	Stack      string            `json:"stack"`
	DryRun     bool              `json:"dryRun"`
	Components []ComponentResult `json:"components"`
	// Manual 是不执行、只在结束时提示的人工项（契约 §2.3：manual 不算失败）。
	Manual []string `json:"manual"`
	// Degraded 是没有 systemd、改成直接后台启动的 unit（契约没说清，见 service.go）。
	Degraded []string `json:"degraded"`
	// Agents 是接线成功的 agent；AgentsFailed 是这次失败的（失败 ⇒ 整次装配失败）。
	Agents       []string `json:"agents"`
	AgentsFailed []string `json:"agentsFailed,omitempty"`
	// AgentsSkipped 说明「服务装完了，但 agent 没接线」的原因（契约 §2.6 规则 7）。
	AgentsSkipped string   `json:"agentsSkipped,omitempty"`
	Failed        string   `json:"failed,omitempty"`
	LogPath       string   `json:"logPath,omitempty"`
	StatePath     string   `json:"statePath,omitempty"`
	Manifest      string   `json:"manifest,omitempty"`
	Warnings      []string `json:"warnings"`
}

// Run 执行一次装配。
//
// 返回的 error 只表示「用法或配方错误」（退出码 2）；装配本身失败写在 Result.Failed
// 里——这样调用方不必从错误字符串里猜是哪一种。
func Run(ctx context.Context, opt Options) (Result, error) {
	r, err := newRunner(opt)
	if err != nil {
		return Result{}, err
	}
	return r.run(ctx)
}

// ---------- runner ----------

type runner struct {
	opt    Options
	out    io.Writer
	errw   io.Writer
	now    func() time.Time
	home   string
	pathEn string
	state  *State
	set    *stack.Set
	agent  *agents.Set
	plan   *stack.Plan
	det    *stack.Detector
	res    Result

	// stepBudget / totalBudget 是执行内核的预算。
	stepBudget  execute.Options
	selected    map[string]bool
	logPath     string
	statePath   string
	lanAddr     string
	lanFallback bool
	// sdReady 缓存「这个 scope 的 systemd 能不能用」的探测结果（一次运行只探一次）。
	sdReady *bool
	// statuses 是 detectAll 的结果：agent 接线要靠它判断「网关在不在」（契约 §2.6 规则 7）。
	statuses map[string]stack.Status
	// componentFailed / agentFailed 分开记：汇总要说清失败发生在哪一段，
	// 「组件全绿」不能代表「整条链路绿」。
	componentFailed string
	agentFailed     string
	// startFn 是降级启动的进程拉起（测试注入替身；生产见 service.go 的 defaultStartDetached）。
	startFn func(execPath string, args, env []string, logPath string) (int, error)
	// secrets 是本次装配见过的敏感值（目前只有网关 key）。所有面向用户/日志的文本
	// 在输出前都过一遍 redact：这是**兜底**，不是唯一防线——错误文案本身也不许拼值。
	secrets []string
}

func newRunner(opt Options) (*runner, error) {
	if opt.Out == nil {
		opt.Out = io.Discard
	}
	if opt.Err == nil {
		opt.Err = io.Discard
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	r := &runner{opt: opt, out: opt.Out, errw: opt.Err, now: opt.Now}
	r.res = Result{Stack: opt.Stack, DryRun: opt.DryRun}

	// 没有 --yes 且不是 tty：不猜，直接用法错误（退出 2）。
	if !opt.DryRun && !opt.Yes && !opt.IsTTY {
		return nil, usagef("非交互环境必须显式加 --yes（想先看计划用 --dry-run）")
	}
	if opt.Stack == "" {
		opt.Stack = stack.DefaultStackID
		r.opt.Stack = opt.Stack
		r.res.Stack = opt.Stack
	}

	r.home = strings.TrimSpace(opt.Home)
	if r.home == "" {
		r.home = homeDir()
	}
	if r.home == "" {
		return nil, usagef("不知道 HOME：无法展开配方里的 ~/ 路径")
	}
	r.pathEn = strings.TrimSpace(opt.PathEnv)
	if r.pathEn == "" {
		r.pathEn = os.Getenv("PATH")
	}
	// PATH 不能为空：写进 unit 的 PATH 若为空，exec 自己再去调 git/node 会直接失败。
	if strings.TrimSpace(r.pathEn) == "" {
		r.pathEn = "/usr/local/bin:/usr/bin:/bin"
	}

	r.plan = nil
	r.det = opt.Detector
	if r.det == nil {
		r.det = stack.NewDetector()
	}
	r.det.Home = r.home

	r.stepBudget = execute.Options{StepTimeout: ApplyStepTimeout, TotalTimeout: ApplyTotalTimeout}
	if opt.Budget.StepTimeout > 0 || opt.Budget.TotalTimeout > 0 {
		r.stepBudget = opt.Budget
	}

	stateDir := strings.TrimSpace(opt.StateDir)
	if stateDir == "" {
		stateDir = defaultStateDir()
	}
	r.statePath = filepath.Join(stateDir, "apply.state.json")
	r.lanAddr, r.lanFallback = r.detectLAN()
	r.state = &State{SchemaVersion: 1, Stack: r.opt.Stack}
	return r, nil
}

func homeDir() string {
	if h := strings.TrimSpace(os.Getenv("HOME")); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}

// defaultStateDir 是状态与日志的位置（契约/任务书：~/.local/state/ai-station）。
func defaultStateDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "ai-station")
	}
	return filepath.Join(homeDir(), ".local", "state", "ai-station")
}

func (r *runner) printf(format string, args ...any) {
	fmt.Fprint(r.out, r.redact(fmt.Sprintf(format, args...)))
}

func (r *runner) warnf(format string, args ...any) {
	msg := r.redact(fmt.Sprintf(format, args...))
	r.res.Warnings = append(r.res.Warnings, strings.TrimSpace(msg))
	fmt.Fprint(r.errw, msg+"\n")
}

// rememberSecret 登记一个敏感值：之后任何经过 printf/fprintf 的文本都会被它打码。
func (r *runner) rememberSecret(secret string) {
	if strings.TrimSpace(secret) == "" {
		return
	}
	for _, s := range r.secrets {
		if s == secret {
			return
		}
	}
	r.secrets = append(r.secrets, secret)
}

// redact 把已知敏感值换成 ***（契约 §2.6 规则 7：key 绝不进日志、进度、错误、dry-run）。
//
// 放在输出这一层是**兜底**：正确的写法是错误文案根本不拼值（见 mergeEnvAppend）。
// 两道一起上，任何一处漏拼都不会把 key 送到终端。
func (r *runner) redact(s string) string {
	for _, secret := range r.secrets {
		if secret == "" {
			continue
		}
		s = strings.ReplaceAll(s, secret, agents.RedactedValue)
	}
	return s
}

// redactError 给返回给调用方的错误也过一遍打码（错误会被拼进汇总与 Result）。
func (r *runner) redactError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(r.redact(err.Error()))
}

func (r *runner) rule(title string) {
	fmt.Fprintf(r.out, "\n%s\n", title)
}

// ---------- 主流程 ----------

func (r *runner) run(ctx context.Context) (Result, error) {
	set, err := stack.Load(r.opt.Recipes...)
	if err != nil {
		return r.res, &UsageError{Msg: "配方有问题：" + err.Error()}
	}
	r.set = set
	agentSet, err := agents.Load(r.opt.Agents...)
	if err != nil {
		return r.res, &UsageError{Msg: "agent 配置有问题：" + err.Error()}
	}
	r.agent = agentSet
	plan, err := set.BuildPlan(r.opt.Stack)
	if err != nil {
		return r.res, &UsageError{Msg: err.Error()}
	}
	r.plan = plan
	r.header()
	if err := r.selectOnly(); err != nil {
		return r.res, err
	}
	if !r.opt.DryRun && !r.opt.Yes {
		// 无 --yes 且是 tty：先把计划摊开，再问一句（契约 §3 / 任务书 §二）。
		r.printPlanSummary()
		ask := r.opt.Ask
		if ask == nil {
			ask = defaultAsk
		}
		if !ask("以上就是要做的事，继续吗？[y/N] ") {
			r.printf("已取消：没有做任何改动。\n")
			return r.res, ErrCancelled
		}
	}
	if !r.opt.DryRun {
		if err := r.openLog(); err != nil {
			return r.res, &UsageError{Msg: err.Error()}
		}
		r.loadState()
	}

	// 装配是一条总预算：每一步在总预算里跑，单步再受自己的预算约束。
	runCtx, cancel := context.WithTimeout(ctx, r.stepBudget.Total())
	defer cancel()

	statuses, err := r.detectAll(runCtx)
	if err != nil {
		return r.res, &UsageError{Msg: err.Error()}
	}
	r.statuses = statuses

	failed := ""
	for _, step := range plan.Steps {
		if !r.selected[step.ID] {
			r.printf("\n[%d/%d] %s —— 跳过（没在 --only 里）\n", step.Order, len(plan.Steps), step.ID)
			r.res.Components = append(r.res.Components, ComponentResult{ID: step.ID, Status: "跳过", Detail: "没在 --only 里"})
			continue
		}
		r.printf("\n[%d/%d] %s —— %s\n", step.Order, len(plan.Steps), step.ID, step.Title)
		recipe := r.set.Recipes[step.ID]
		st := statuses[step.ID]
		if err := r.applyComponent(runCtx, recipe, st); err != nil {
			r.printf("  ✗ %s\n", err.Error())
			r.res.Components = append(r.res.Components, ComponentResult{ID: step.ID, Status: "失败", Detail: err.Error()})
			r.componentFailed = step.ID + "：" + err.Error()
			failed = r.componentFailed
			break // 失败即停：依赖它的组件不再继续（契约 §4.6）
		}
	}

	if r.componentFailed == "" {
		// 契约 §2.6 规则 7 只把「网关不存在 / 读不到 key / 没有可用条目」列为「只跳过、不判失败」；
		// **写不进去、合并失败、verify 不过**都是真失败，必须让退出码非零——
		// 否则用户会看到「全部装好、验收通过」，而 agent 一个都没接上。
		if af := r.agentsPhase(runCtx); af != "" {
			r.agentFailed = af
			failed = af
		}
		if !r.opt.DryRun {
			r.registerManifest()
		}
	}

	r.summary(failed)
	r.res.Failed = failed
	if !r.opt.DryRun {
		r.saveState()
		r.res.LogPath = r.logPath
		r.res.StatePath = r.statePath
	}
	return r.res, nil
}

// header 先说清「这次要干什么、会不会动系统」。
func (r *runner) header() {
	mode := "真装配"
	if r.opt.DryRun {
		mode = "演练（--dry-run）：不会改动任何东西"
	}
	r.printf("装配档位 %s：%s\n", r.plan.Stack, r.plan.Title)
	if r.plan.Desc != "" {
		r.printf("%s\n", r.plan.Desc)
	}
	r.printf("模式：%s\n", mode)
	if len(r.opt.Recipes) > 0 {
		r.printf("追加配方目录：%s\n", strings.Join(r.opt.Recipes, "、"))
	}
	if r.lanFallback {
		r.printf("注意：取不到本机局域网地址，unit 里的 %s 用 127.0.0.1 替换——只本机能配对。\n",
			stack.ServiceLANAddressPlaceholder)
	} else {
		r.printf("本机局域网地址：%s（替换 unit 里的 %s）\n", r.lanAddr, stack.ServiceLANAddressPlaceholder)
	}
}

// printPlanSummary 是 tty 确认前的那份「要干什么」清单：组件 / 安装方式 / 运行方式 / 验收。
func (r *runner) printPlanSummary() {
	r.rule("计划")
	manual := 0
	for _, s := range r.plan.Steps {
		if !r.selected[s.ID] {
			continue
		}
		if s.Manual {
			manual++
		}
		r.printf("%d. %s —— %s [%s]\n", s.Order, s.ID, s.Title, s.Role)
		r.printf("   安装 : %s\n", s.Installer)
		if s.Service != nil {
			r.printf("   运行 : %s\n", serviceLine(s.Service))
		}
		r.printf("   验收 : %s\n", strings.Join(s.Verify, " · "))
	}
	if manual > 0 {
		r.printf("其中 %d 项是人工步骤（装配不执行，结束时提醒你）。\n", manual)
	}
	if len(r.agent.Agents) > 0 {
		r.printf("配置 : 会把本机已装的 agent 接到网关（%d 份配方；key 一律打码、只改点名的键）\n", len(r.agent.Agents))
	}
}

func serviceLine(s *stack.ServiceView) string {
	if s.Manager == stack.ServiceNone {
		return "不需要服务管理器"
	}
	line := s.Manager + " " + s.Unit
	if s.Enable {
		line += " · enable --now"
	}
	return line
}

// defaultAsk 是最朴素的确认：读一行 stdin，y / yes 才算继续。
func defaultAsk(prompt string) bool {
	fmt.Print(prompt)
	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(sc.Text()))
	return ans == "y" || ans == "yes"
}

// selectOnly 把 --only 展开成「点名组件 + dependsOn 必需闭包」。
func (r *runner) selectOnly() error {
	r.selected = map[string]bool{}
	if len(r.opt.Only) == 0 {
		for _, s := range r.plan.Steps {
			r.selected[s.ID] = true
		}
		return nil
	}
	var ids []string
	for _, raw := range r.opt.Only {
		for _, id := range strings.Split(raw, ",") {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, ok := r.set.Recipes[id]; !ok {
				return usagef("--only 里没有这个组件：%s（可用：%s）", id, strings.Join(r.set.RecipeIDs(), ", "))
			}
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return usagef("--only 给空了")
	}
	inPlan := map[string]bool{}
	for _, s := range r.plan.Steps {
		inPlan[s.ID] = true
	}
	var add func(id string)
	add = func(id string) {
		if r.selected[id] {
			return
		}
		if !inPlan[id] {
			return
		}
		r.selected[id] = true
		for _, dep := range r.set.Recipes[id].DependsOn {
			add(dep)
		}
	}
	for _, id := range ids {
		if !inPlan[id] {
			return usagef("组件 %s 不在档位 %s 的计划里", id, r.plan.Stack)
		}
		add(id)
	}
	// 依赖闭包是「必需」的：缺了它，点名的组件装上也跑不起来，所以要说清补了谁。
	var added []string
	for _, s := range r.plan.Steps {
		if r.selected[s.ID] && !contains(ids, s.ID) {
			added = append(added, s.ID)
		}
	}
	if len(added) > 0 {
		r.printf("--only 展开：额外包含必需的依赖 %s\n", strings.Join(added, "、"))
	}
	return nil
}

// detectAll 逐个探测现状（只读）：在位就打印证据并跳过安装（契约 §4.6）。
func (r *runner) detectAll(ctx context.Context) (map[string]stack.Status, error) {
	list, err := r.set.Detect(ctx, r.plan.Stack, r.det)
	if err != nil {
		return nil, err
	}
	out := make(map[string]stack.Status, len(list))
	for _, st := range list {
		out[st.ID] = st
	}
	return out, nil
}

// applyComponent 是一个组件的四段式：detect → install → service → verify。
//
// 结局只在**验收通过之后**才写进 Result/状态文件：失败的那个组件不该以「已安装」出现。
func (r *runner) applyComponent(ctx context.Context, recipe *stack.Recipe, st stack.Status) error {
	installed := st.Installed
	evidence := strings.Join(st.Evidence, " · ")

	// 全人工的组件：不算失败（契约 §2.3），但也确实没装，所以既不跑 verify 也不记成已完成。
	if allManualInstall(recipe) {
		if evidence != "" {
			r.printf("  detect : %s\n", evidence)
		}
		r.printf("  install: 人工（%s）——本次不执行\n", describeManual(recipe))
		r.res.Components = append(r.res.Components, ComponentResult{ID: recipe.ID, Status: "人工", Detail: describeManual(recipe)})
		// 契约 §7.1：纯人工组件也要进「人工 N 项」的收尾提醒
		// （只在组件内部有 manual+可执行混合时填 res.Manual 会让纯人工组件在收尾时消失）。
		r.res.Manual = append(r.res.Manual, recipe.ID+"："+describeManual(recipe))
		return nil
	}

	status := "已安装"
	switch {
	case installed:
		status = "已在位"
		r.printf("  detect : 已在位（%s）\n", evidence)
		r.printf("  install: 跳过（已在位，不重复下载/解包）\n")
	default:
		if evidence != "" {
			r.printf("  detect : 不在位（%s）\n", evidence)
		} else {
			r.printf("  detect : 不在位\n")
		}
		// 状态文件只用来告诉用户「上次跑到哪」：跳过安装的判据始终是 detect，不是它。
		if _, ok := r.state.doneComponent(recipe.ID); ok {
			r.printf("  install: 状态文件显示上次装过；仍以 detect 为准重新装\n")
		}
		if err := r.install(ctx, recipe); err != nil {
			return err
		}
	}
	if err := r.ensureService(ctx, recipe); err != nil {
		return err
	}
	if err := r.verifyComponent(ctx, recipe); err != nil {
		return err
	}
	r.res.Components = append(r.res.Components, ComponentResult{ID: recipe.ID, Status: status, Detail: evidence})
	if !r.opt.DryRun {
		r.recordComponent(recipe.ID, status)
	}
	return nil
}

// allManualInstall 表示这个组件没有无人值守的安装方式（install[] 全是 manual）。
func allManualInstall(recipe *stack.Recipe) bool {
	if len(recipe.Install) == 0 {
		return true
	}
	for _, is := range recipe.Install {
		if is.Installer != stack.InstallerManual {
			return false
		}
	}
	return true
}

func describeManual(recipe *stack.Recipe) string {
	var parts []string
	for _, is := range recipe.Install {
		if is.Installer != stack.InstallerManual {
			continue
		}
		parts = append(parts, manualText(is))
	}
	return joinOr(parts, "没有无人值守方式")
}

// verifyComponent 按配方判据验收：不过就算失败（契约 §2.4）。
func (r *runner) verifyComponent(ctx context.Context, recipe *stack.Recipe) error {
	allowCommand := recipe.Builtin
	if r.opt.DryRun {
		for _, c := range recipe.Verify {
			r.printf("  verify : 将按判据验收 %s\n", describeCheck(c))
		}
		return nil
	}
	deadline := r.now().Add(verifyWaitTimeout)
	for {
		results := r.det.Verify(ctx, recipe.Verify, allowCommand)
		ok := true
		for _, res := range results {
			if !res.OK {
				ok = false
				break
			}
		}
		if ok {
			for _, res := range results {
				r.printf("  verify : ✓ %s\n", res.Detail)
			}
			return nil
		}
		if r.now().After(deadline) || ctx.Err() != nil {
			var bad []string
			for _, res := range results {
				if res.OK {
					continue
				}
				bad = append(bad, res.Detail)
			}
			return fmt.Errorf("验收没过（等了 %s）：%s", verifyWaitTimeout, strings.Join(bad, "；"))
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func describeCheck(c stack.Check) string {
	return strings.Join(stack.DescribeVerify([]stack.Check{c}), "")
}

// summary 是收尾那段：成功/失败、人工项、agent 接线、日志与状态文件在哪。
func (r *runner) summary(failed string) {
	r.rule("装配结果")
	switch {
	case r.opt.DryRun && failed == "":
		r.printf("演练完成：上面列出的每一步都没有执行，也没有验收（真跑时才验收）。\n")
	case r.componentFailed != "":
		r.printf("✗ 失败（组件装配）：%s\n", r.componentFailed)
		r.printf("  失败即停：依赖它的组件这次没有继续（契约 §4.6）。修好之后直接重跑，已完成的会显示「已在位」。\n")
	case r.agentFailed != "":
		r.printf("✓ 组件：%d/%d 通过验收（安装与运行这一段没问题）。\n", r.componentsDone(), r.componentsSelected())
		r.printf("✗ 失败（agent 接线）：%s\n", r.agentFailed)
		r.printf("  **整条链路不算装好**：组件跑起来了，但 agent 没接到网关（退出码 1）。修好后重跑即可，组件会显示「已在位」。\n")
	default:
		r.printf("✓ 档位 %s 的组件都通过验收。\n", r.plan.Stack)
	}
	if len(r.res.Degraded) > 0 {
		r.printf("! 降级：%s 没有 systemd 可用，已改为直接后台启动（不随开机自启）。\n", strings.Join(r.res.Degraded, "、"))
	}
	if len(r.res.Manual) > 0 {
		r.printf("! 人工 %d 项（本次不执行）：\n", len(r.res.Manual))
		for _, m := range r.res.Manual {
			r.printf("    - %s\n", m)
		}
		r.printf("  这些装完之后，重跑一次 `ai-stationd stack status --stack %s` 复核。\n", r.plan.Stack)
	}
	if r.res.AgentsSkipped != "" {
		r.printf("! agent 未接线：%s\n", r.res.AgentsSkipped)
	}
	if len(r.res.Agents) > 0 || len(r.res.AgentsFailed) > 0 {
		line := fmt.Sprintf("agent 接线：%d 通过", len(r.res.Agents))
		if len(r.res.Agents) > 0 {
			line += "（" + strings.Join(r.res.Agents, "、") + "）"
		}
		if n := len(r.res.AgentsFailed); n > 0 {
			line += fmt.Sprintf("、%d 失败（%s）", n, strings.Join(r.res.AgentsFailed, "、"))
		}
		r.printf("%s\n", line)
	}
	if r.opt.DryRun {
		r.printf("这是演练：上面每一步都没有执行，状态与日志文件也没有创建。\n")
		return
	}
	r.printf("审计日志：%s（只有时间/步骤/argv/退出码/耗时，不含输出）\n", r.logPath)
	r.printf("状态文件：%s（重跑从断点继续）\n", r.statePath)
}

// componentsDone 数出这次验收通过的组件（已安装/已在位）。
func (r *runner) componentsDone() int {
	n := 0
	for _, c := range r.res.Components {
		if c.Status == "已安装" || c.Status == "已在位" {
			n++
		}
	}
	return n
}

// componentsSelected 是这次真正要装的组件数（--only 之外的跳过不算）。
func (r *runner) componentsSelected() int {
	n := 0
	for _, s := range r.plan.Steps {
		if r.selected[s.ID] {
			n++
		}
	}
	return n
}

// ---------- 步骤执行 ----------

// step 是一条要执行的步骤：要么是一条常量 argv，要么是 daemon 自己做的文件操作。
//
// dry-run 只读它、不跑它：这样「演练会做什么」与「真跑会做什么」是同一份数据，
// 不会出现两套说法。
type step struct {
	Title string
	Argv  []string
	Do    func(ctx context.Context) error
	// Writes 是这一步会写的文件（dry-run 展示）。
	Writes []string
	// Show 是 dry-run 里额外要展示的内容（unit 全文、argv 之外的等价动作说明）。
	Show string
}

// runSteps 顺序执行一组步骤；任一步失败就停。
func (r *runner) runSteps(ctx context.Context, scope string, steps []step) error {
	for _, st := range steps {
		if r.opt.DryRun {
			r.printDryStep(scope, st)
			continue
		}
		if st.Argv != nil {
			res := execute.Run(ctx, r.opt.Runner, r.stepBudget, st.Argv)
			r.audit(scope, st.Title, st.Argv, res.ExitCode, res.Duration)
			if !res.OK() {
				note, _ := res.Note(r.stepBudget)
				if tail := strings.TrimSpace(string(res.Output)); tail != "" {
					note += "\n" + indent(tailText(tail, 12))
				}
				return fmt.Errorf("%s：%s", st.Title, note)
			}
			r.printf("  ✓ %s\n", st.Title)
			continue
		}
		if st.Do != nil {
			start := r.now()
			err := st.Do(ctx)
			r.audit(scope, st.Title, nil, exitOf(err), r.now().Sub(start))
			if err != nil {
				return fmt.Errorf("%s：%w", st.Title, err)
			}
			r.printf("  ✓ %s\n", st.Title)
		}
	}
	return nil
}

func (r *runner) printDryStep(scope string, st step) {
	r.printf("  · [%s] %s\n", scope, st.Title)
	if len(st.Argv) > 0 {
		r.printf("      argv : %s\n", strings.Join(st.Argv, " "))
	}
	for _, w := range st.Writes {
		r.printf("      写   : %s\n", w)
	}
	if st.Show != "" {
		for _, line := range strings.Split(strings.TrimRight(st.Show, "\n"), "\n") {
			r.printf("      | %s\n", line)
		}
	}
}

func exitOf(err error) int {
	if err == nil {
		return 0
	}
	return 1
}

// tailText 只留尾部 n 行：命令失败时给上下文，但不要一屏刷过去。
func tailText(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return "…（只显示最后 " + fmt.Sprint(n) + " 行）\n" + strings.Join(lines[len(lines)-n:], "\n")
}

func indent(s string) string {
	var b strings.Builder
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		b.WriteString("        ")
		b.WriteString(sc.Text())
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
