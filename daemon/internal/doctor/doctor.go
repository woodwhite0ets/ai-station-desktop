// Package doctor 实现 GET /api/doctor：只读体检「要把这台工作站装好配好，还差什么」。
//
// 与 internal/selftest 的分工（契约 §10）：
//   - selftest 断言「现在是否正常」，结论是 OK / FAIL；
//   - doctor 逐项说明「装了没 / 配了没 / 会不会出问题」，并给出怎么补。
//
// 安全边界：本包只读文件、/proc、系统状态与 PATH，**只有一个例外**：
// sudo-rule 那一条会执行 `sudo -n -l`（只读列举自己的 sudo 权限，见契约 §10）。
// Fix.Command 只是给用户复制的文本，daemon 从不运行它；agent-cli 这一条也不触发
// 工具扫描，只读 /api/tools 白名单扫描（internal/toolchain）的缓存。
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"ai-station-desktop/daemon/internal/manifest"
	"ai-station-desktop/daemon/internal/settings"
	"ai-station-desktop/daemon/internal/toolchain"
)

// Status 是单条检查的结论，语义见契约 §10。
type Status string

const (
	StatusOK   Status = "ok"   // 已达要求
	StatusWarn Status = "warn" // 能用但建议改
	StatusFail Status = "fail" // 装不成或跑不对
	StatusSkip Status = "skip" // 本机不适用（detail 必须解释）
)

// 检查分组：前端按这三组显示。
const (
	GroupPlatform = "platform"
	GroupDeps     = "deps"
	GroupConfig   = "config"
)

// 缓存时长：探测成本介于 /api/services（3s）与 /api/tools（60s）之间。
const DefaultCacheTTL = 10 * time.Second

// Fix 是一条「怎么补」的建议。Command 可缺省，表示没有单条命令能代劳，
// 只能人工改配置——此时前端不要渲染空代码框。
type Fix struct {
	Summary string `json:"summary"`
	Command string `json:"command,omitempty"`
}

// Check 是体检里的一项。
type Check struct {
	ID     string `json:"id"`
	Group  string `json:"group"`
	Title  string `json:"title"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
	// Code 是给程序看的细分结论（可选）。目前只有 sudo-rule 用：
	// installed / wider / stale / missing —— 动作目录据此决定按钮能不能亮。
	Code string `json:"code,omitempty"`
	Fix  *Fix   `json:"fix,omitempty"`
}

// Platform 是本机平台画像；探测不到的字段留空或 false，不编造。
type Platform struct {
	OS        string `json:"os"`
	Distro    string `json:"distro"`
	Kernel    string `json:"kernel"`
	Arch      string `json:"arch"`
	Systemd   bool   `json:"systemd"`
	Container bool   `json:"container"`
	WSL       bool   `json:"wsl"`
	User      string `json:"user"`
	IsRoot    bool   `json:"isRoot"`
}

// Summary 是四态计数；Ready 只在 fail 与 warn 都为 0 时为 true。
type Summary struct {
	OK    int  `json:"ok"`
	Warn  int  `json:"warn"`
	Fail  int  `json:"fail"`
	Skip  int  `json:"skip"`
	Ready bool `json:"ready"`
}

// Result 是 GET /api/doctor 的响应体。
type Result struct {
	GeneratedAt string   `json:"generatedAt"`
	Platform    Platform `json:"platform"`
	Summary     Summary  `json:"summary"`
	Checks      []Check  `json:"checks"`
}

// Probes 是可注入的只读探针集合：生产走系统默认实现，测试用替身。
type Probes struct {
	GOOS     string
	GOARCH   string
	ReadFile func(string) ([]byte, error)
	Stat     func(string) (os.FileInfo, error)
	LookPath func(string) (string, error)
	Geteuid  func() int
	Getenv   func(string) string
	Username func() (string, error)
	// CachedTools 只读 /api/tools 的扫描缓存（同一个 Scanner 有 60 秒缓存）。
	// 它绝不触发扫描：体检不产生子进程，没有缓存就 skip。
	CachedTools func() (toolchain.Response, bool)
	// SudoRule 返回「现在应该长什么样」的提权规则（由 main 从 internal/actions 注入）。
	// 第二个返回值为 false 表示生成不出来（认不出发行版 / 命令解析不到）。
	SudoRule func() (SudoRule, bool)
	// SudoList 执行 `sudo -n -l`（本包唯一允许的子进程），返回合并输出。
	// 为 nil 时 sudo-rule 只能 skip（测试默认就是这样，绝不真跑 sudo）。
	SudoList func() ([]byte, error)
	Now      func() time.Time
}

// SudoRule 是 doctor 要核对的提权规则快照（内容与命令清单都来自 internal/actions 的渲染）。
type SudoRule struct {
	Path     string
	Content  string
	SHA256   string
	Commands []string
	Alias    string
}

// sudoListTimeout 约束 `sudo -n -l`：卡在 D-Bus/密码提示上不能把 /api/doctor 拖住。
const sudoListTimeout = 3 * time.Second

// DefaultSudoList 是 `sudo -n -l` 的生产实现：只读列举，不带任何命令参数。
func DefaultSudoList() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sudoListTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sudo", "-n", "-l").CombinedOutput()
	if len(out) > 32<<10 {
		out = out[len(out)-(32<<10):]
	}
	return out, err
}

func (p Probes) withDefaults() Probes {
	if p.GOOS == "" {
		p.GOOS = runtime.GOOS
	}
	if p.GOARCH == "" {
		p.GOARCH = runtime.GOARCH
	}
	if p.ReadFile == nil {
		p.ReadFile = os.ReadFile
	}
	if p.Stat == nil {
		p.Stat = os.Stat
	}
	if p.LookPath == nil {
		p.LookPath = exec.LookPath
	}
	if p.Geteuid == nil {
		p.Geteuid = os.Geteuid
	}
	if p.Getenv == nil {
		p.Getenv = os.Getenv
	}
	if p.Username == nil {
		p.Username = currentUsername
	}
	if p.Now == nil {
		p.Now = time.Now
	}
	return p
}

func currentUsername() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

// Checker 是体检执行器：带 10 秒缓存，避免每次请求都扫一遍 /proc 与 PATH。
type Checker struct {
	Cfg      settings.Config
	Probes   Probes
	CacheTTL time.Duration

	mu      sync.Mutex
	cached  *Result
	cacheAt time.Time
	probed  int // 实际探测次数（测试用计数，不进响应体）
}

// ProbeCount 返回真正执行过的探测轮数（缓存命中不计）。
func (c *Checker) ProbeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.probed
}

// Cached 只返回上次结果，不触发探测。
func (c *Checker) Cached() (Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached == nil {
		return Result{}, false
	}
	return *c.cached, true
}

// Get 返回体检结果；缓存期内直接复用，不重新探测。
func (c *Checker) Get() Result {
	ttl := c.CacheTTL
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	// 持锁探测：并发请求排队等第一轮结果，不会各自扫一遍。
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached != nil && time.Since(c.cacheAt) < ttl {
		return *c.cached
	}
	res := c.run()
	c.cached, c.cacheAt = &res, time.Now()
	c.probed++
	return res
}

// Run 强制探一遍（不看 TTL）并刷新缓存，供测试与将来的「立即复查」用。
// 与 Get 唯一的区别是不复用旧结果，返回路径同样写缓存。
func (c *Checker) Run() Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	res := c.run()
	c.cached, c.cacheAt = &res, time.Now()
	c.probed++
	return res
}

func (c *Checker) run() Result {
	p := c.Probes.withDefaults()
	env := p.inspect(c.Cfg)

	checks := make([]Check, 0, 15)
	// platform 组
	checks = append(checks,
		env.checkOS(),
		env.checkSystemd(),
		env.checkContainer(),
		env.checkWSL(),
		env.checkRuntimeUser(),
	)
	// deps 组
	checks = append(checks,
		env.checkCurl(p),
		env.checkDocker(p),
		env.checkNode(p),
		env.checkGit(p),
		env.checkAgentCLI(p),
	)
	// config 组
	checks = append(checks,
		env.checkToken(c.Cfg),
		env.checkListenAddr(c.Cfg),
		env.checkServices(c.Cfg, p),
		env.checkSelftest(c.Cfg, p),
		env.checkSudoRule(p),
	)

	res := Result{
		GeneratedAt: p.Now().Format(time.RFC3339),
		Platform:    env.platform(),
		Checks:      checks,
	}
	for _, ck := range checks {
		switch ck.Status {
		case StatusOK:
			res.Summary.OK++
		case StatusWarn:
			res.Summary.Warn++
		case StatusFail:
			res.Summary.Fail++
		case StatusSkip:
			res.Summary.Skip++
		}
	}
	res.Summary.Ready = res.Summary.Fail == 0 && res.Summary.Warn == 0
	return res
}

// environment 是一轮体检里只读采到的本机事实（一次采集，各项检查只读它）。
type environment struct {
	goos   string
	goarch string
	kernel string
	distro string
	// distroID 是 os-release 的 ID 与 ID_LIKE 拼接后的小写串，用来选包管理器。
	distroID     string
	user         string
	uid          int
	isRoot       bool
	systemdDir   bool
	systemctl    string
	systemd      bool
	container    bool
	containerHit string
	wsl          bool
	listenAddr   string
	listenHost   string
	loopback     bool
	allIfaces    bool
}

func (p Probes) inspect(cfg settings.Config) environment {
	e := environment{goos: p.GOOS, goarch: p.GOARCH}

	// 发行版：/etc/os-release 是 systemd 系与大多数发行版的通用位置。
	osRel := parseOSRelease(readOrNil(p, "/etc/os-release"))
	e.distro = strings.TrimSpace(osRel["PRETTY_NAME"])
	if e.distro == "" {
		e.distro = strings.Join(nonEmpty(osRel["NAME"], osRel["VERSION"]), " ")
	}
	e.distroID = strings.ToLower(osRel["ID"] + " " + osRel["ID_LIKE"])

	if e.goos == "linux" {
		e.kernel = strings.TrimSpace(string(readOrNil(p, "/proc/sys/kernel/osrelease")))
		if e.kernel == "" {
			// 老内核没有 osrelease，退一步用 /proc/version 的第一个词。
			if fields := strings.Fields(string(readOrNil(p, "/proc/version"))); len(fields) > 0 {
				e.kernel = fields[0]
			}
		}
	}

	// systemd：目录存在 + systemctl 可查（两者缺一都判不可判定）。
	if _, err := p.Stat("/run/systemd/system"); err == nil {
		e.systemdDir = true
	}
	if path, err := p.LookPath("systemctl"); err == nil {
		e.systemctl = path
	}
	e.systemd = e.systemdDir && e.systemctl != ""

	// 容器：/.dockerenv 或 init 的 cgroup 命中常见运行时关键字。
	e.containerHit = containerMarkerFromCgroup(string(readOrNil(p, "/proc/1/cgroup")))
	if _, err := p.Stat("/.dockerenv"); err == nil {
		e.container, e.containerHit = true, "docker"
	} else if e.containerHit != "" {
		e.container = true
	}

	// WSL：/proc/version 里带 microsoft。
	if strings.Contains(strings.ToLower(string(readOrNil(p, "/proc/version"))), "microsoft") {
		e.wsl = true
	}

	// 运行身份：uid 是真相，用户名先按 uid 查 /etc/passwd，$USER 只做兜底
	// （实测踩过：sudo/终端环境里 $USER=root 而 uid 是 1000）。
	e.uid = p.Geteuid()
	e.isRoot = e.uid == 0
	if u, err := p.Username(); err == nil {
		e.user = strings.TrimSpace(u)
	}
	if e.user == "" {
		e.user = strings.TrimSpace(p.Getenv("USER"))
	}

	e.listenAddr = strings.TrimSpace(cfg.Addr)
	e.listenHost = hostPart(e.listenAddr)
	e.loopback, e.allIfaces = classifyHost(e.listenHost)
	return e
}

func (e environment) platform() Platform {
	return Platform{
		OS:        e.goos,
		Distro:    e.distro,
		Kernel:    e.kernel,
		Arch:      e.goarch,
		Systemd:   e.systemd,
		Container: e.container,
		WSL:       e.wsl,
		User:      e.user,
		IsRoot:    e.isRoot,
	}
}

func readOrNil(p Probes, path string) []byte {
	b, err := p.ReadFile(path)
	if err != nil {
		return nil
	}
	return b
}

// parseOSRelease 解析 KEY="value" 形式的 os-release；坏行跳过，不报错。
func parseOSRelease(b []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	return out
}

func containerMarkerFromCgroup(s string) string {
	low := strings.ToLower(s)
	for _, marker := range []string{"docker", "lxc", "kubepods"} {
		if strings.Contains(low, marker) {
			return marker
		}
	}
	return ""
}

func nonEmpty(items ...string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// hostPart 取监听地址的主机部分：拆不开（没有冒号）时把整串当主机名。
func hostPart(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

// classifyHost 判断监听主机：空串与 0.0.0.0 / :: 都是「所有网卡」。
func classifyHost(host string) (loopback, allIfaces bool) {
	h := strings.TrimSpace(host)
	switch {
	case h == "":
		return false, true
	case strings.EqualFold(h, "localhost"):
		return true, false
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false, false // 具体主机名：按非回环处理（可能解析到内网地址）
	}
	return ip.IsLoopback(), ip.IsUnspecified()
}

// pkgInstall 按本机发行版给出装包命令；探测不到发行版时只给 summary，不瞎猜。
// 带 sudo 的命令一律在 summary 里点明量级（契约 §10）。
func (e environment) pkgInstall(pkg, summary string) *Fix {
	f := &Fix{Summary: summary}
	id := e.distroID
	switch {
	case strings.Contains(id, "debian"), strings.Contains(id, "ubuntu"):
		f.Command = "sudo apt-get install -y " + pkg
	case strings.Contains(id, "arch"), strings.Contains(id, "manjaro"):
		f.Command = "sudo pacman -S --needed " + pkg
	case strings.Contains(id, "fedora"), strings.Contains(id, "rhel"), strings.Contains(id, "centos"):
		f.Command = "sudo dnf install -y " + pkg
	}
	if f.Command != "" {
		f.Summary = summary + "（需要管理员权限，会修改系统）"
	}
	return f
}

// ---------- platform 组 ----------

func (e environment) checkOS() Check {
	c := Check{ID: "os", Group: GroupPlatform, Title: "操作系统与发行版"}
	if e.goos != "linux" {
		// 前提（Linux 工作站）不存在：这条不适用，不是「能用但不建议」。
		c.Status = StatusSkip
		c.Detail = fmt.Sprintf("本机是 %s/%s：守护进程只面向 Linux，桌面端的本机模式不需要它", e.goos, e.goarch)
		return c
	}
	c.Status = StatusOK
	parts := []string{"Linux"}
	if e.distro != "" {
		parts = append(parts, e.distro)
	}
	if e.kernel != "" {
		parts = append(parts, "内核 "+e.kernel)
	}
	parts = append(parts, e.goarch)
	c.Detail = strings.Join(parts, " · ")
	return c
}

func (e environment) checkSystemd() Check {
	c := Check{ID: "systemd", Group: GroupPlatform, Title: "systemd 可用（服务状态可判定）"}
	if e.systemd {
		c.Status = StatusOK
		c.Detail = "systemd 可用：/run/systemd/system 存在，systemctl 在 " + e.systemctl
		return c
	}
	// 前提（以 systemd 启动）不存在：这条不适用，服务状态改由端口探针判定。
	c.Status = StatusSkip
	switch {
	case !e.systemdDir && e.systemctl == "":
		c.Detail = "/run/systemd/system 不存在，PATH 里也没有 systemctl：这台机器没以 systemd 启动，服务状态不可判定（容器与 Alpine 常见），清单里的 systemd 条目会显示不可用"
	case e.systemdDir && e.systemctl == "":
		c.Detail = "/run/systemd/system 存在，但 PATH 里没有 systemctl：服务状态不可判定（daemon 的 PATH 太窄时常见，检查 unit 里的 Environment=PATH=）"
	default:
		c.Detail = "systemctl 在 " + e.systemctl + "，但 /run/systemd/system 不存在：这台机器没以 systemd 启动（容器里常见）"
	}
	switch {
	case e.container:
		// 容器里没有 init 是常态，教人装 systemd 是错建议。
		c.Fix = &Fix{Summary: "容器里没有 systemd 是常态，不要在里面装 systemd：把 daemon 跑在宿主机上，或接受服务状态改用端口探针判定"}
	case e.systemctl != "":
		c.Fix = &Fix{Summary: "这台机器装了 systemctl 但没以 systemd 启动（WSL/容器常见）：装包帮不上忙，服务状态请改用端口探针"}
	default:
		c.Fix = e.pkgInstall("systemd", "装 systemd 由它托管 daemon；不装则服务状态一律不可判定，只能用端口探针")
	}
	return c
}

func (e environment) checkContainer() Check {
	c := Check{ID: "container", Group: GroupPlatform, Title: "不在容器里运行"}
	if !e.container {
		c.Status = StatusOK
		c.Detail = "没有检测到容器特征（/.dockerenv、/proc/1/cgroup）"
		return c
	}
	c.Status = StatusWarn
	c.Detail = fmt.Sprintf("检测到容器环境（%s）：systemd 服务状态、SSH 存活这类检查会失真，服务清单主要靠端口探针；/api/wireguard 可能读不到", e.containerHit)
	return c
}

func (e environment) checkWSL() Check {
	c := Check{ID: "wsl", Group: GroupPlatform, Title: "不在 WSL 里运行"}
	if !e.wsl {
		c.Status = StatusOK
		c.Detail = "没有 WSL 特征（/proc/version 不含 microsoft）"
		return c
	}
	c.Status = StatusWarn
	c.Detail = "在 WSL 里运行：WSL 默认不启用 systemd，服务状态不可判定。在 /etc/wsl.conf 里写 [boot] systemd=true，然后 wsl --shutdown 重进"
	c.Fix = &Fix{Summary: "开启 WSL 的 systemd 支持后重启 WSL；不改的话请把服务状态检查交给端口探针"}
	return c
}

func (e environment) checkRuntimeUser() Check {
	c := Check{ID: "runtime-user", Group: GroupPlatform, Title: "以工作站用户运行（不是 root）"}
	if !e.isRoot {
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("以 %s 运行（uid %d），符合 packaging/ai-stationd.service 的用户身份约定", displayUser(e.user), e.uid)
		return c
	}
	c.Status = StatusWarn
	c.Detail = "以 root 运行：自检脚本依赖用户环境（HOME/PATH、systemctl --user），用 root 会大面积误报；按 packaging/ai-stationd.service 用工作站用户启动，只在需要时加两个 ambient caps"
	c.Fix = &Fix{
		Summary: "把 unit 的 User=/Group=/Environment=HOME 改成工作站用户后重启 daemon（需要管理员权限，会改 systemd unit）",
		Command: "sudo systemctl edit --full ai-stationd",
	}
	return c
}

func displayUser(u string) string {
	if strings.TrimSpace(u) == "" {
		return "未知用户"
	}
	return u
}

// ---------- deps 组（只查 PATH，不执行） ----------

func (e environment) checkCurl(p Probes) Check {
	c := Check{ID: "curl", Group: GroupDeps, Title: "curl 或 wget 可用"}
	curlPath, curlErr := p.LookPath("curl")
	if curlErr == nil && curlPath != "" {
		c.Status = StatusOK
		c.Detail = "curl 可用：" + curlPath
		return c
	}
	wgetPath, err := p.LookPath("wget")
	if err == nil && wgetPath != "" {
		c.Status = StatusOK
		c.Detail = "没有 curl，但有 wget 可用（bootstrap 与探活都支持它）：" + wgetPath
		return c
	}
	c.Status = StatusFail
	c.Detail = "PATH 里既没有 curl 也没有 wget：bootstrap 的下载与探活都跑不了"
	c.Fix = e.pkgInstall("curl", "装 curl（wget 也能兜底）")
	return c
}

func (e environment) checkDocker(p Probes) Check {
	c := Check{ID: "docker", Group: GroupDeps, Title: "docker（可选）"}
	if path, err := p.LookPath("docker"); err == nil && path != "" {
		c.Status = StatusOK
		c.Detail = "docker 可用：" + path
		return c
	}
	c.Status = StatusSkip
	c.Detail = "PATH 里没有 docker：不用容器就不需要它；清单里的 docker 条目会显示不可用"
	return c
}

func (e environment) checkNode(p Probes) Check {
	return e.checkSimpleDep(p, "node", "node", "nodejs npm", "Node.js 可用",
		"PATH 里没有 node：大多数 AI agent CLI 靠 npm 安装（claude / codex / gemini 等）")
}

func (e environment) checkGit(p Probes) Check {
	return e.checkSimpleDep(p, "git", "git", "git", "git 可用",
		"PATH 里没有 git：agent 拉仓库、看 diff 都依赖它")
}

// checkSimpleDep 是「PATH 里有就算 ok，没有就 warn + 装包命令」的公共形态。
// pkg 是三种发行版里同名的安装包（不唯一时按 Debian 的叫法给，summary 里说明用途）。
func (e environment) checkSimpleDep(p Probes, id, bin, pkg, title, missing string) Check {
	c := Check{ID: id, Group: GroupDeps, Title: title}
	if path, err := p.LookPath(bin); err == nil && path != "" {
		c.Status = StatusOK
		c.Detail = bin + " 可用：" + path
		return c
	}
	c.Status = StatusWarn
	c.Detail = missing
	c.Fix = e.pkgInstall(pkg, "用发行版包管理器安装 "+bin)
	return c
}

func (e environment) checkAgentCLI(p Probes) Check {
	c := Check{ID: "agent-cli", Group: GroupDeps, Title: "至少装了一个 AI agent CLI"}
	if p.CachedTools == nil {
		c.Status = StatusSkip
		c.Detail = "工具扫描缓存不可用，无法判定装了哪些 AI agent"
		return c
	}
	resp, ok := p.CachedTools()
	if !ok {
		// 绝不为了这一条去跑 17 个 --version：只读 /api/tools 已经算好的缓存。
		c.Status = StatusSkip
		c.Detail = "还没有工具扫描结果，稍后重试：体检只读 /api/tools 的扫描缓存，不会为了这条结论去跑子进程"
		return c
	}
	if !resp.Available {
		c.Status = StatusSkip
		c.Detail = "工具扫描不可用：" + resp.Reason
		return c
	}
	total, missing := 0, 0
	installed := make([]string, 0, 4)
	var firstMissing *toolchain.Tool
	for i := range resp.Items {
		it := resp.Items[i]
		if it.Category != toolchain.CatAgent {
			continue
		}
		total++
		if it.Installed {
			installed = append(installed, it.ID)
			continue
		}
		missing++
		if firstMissing == nil {
			firstMissing = &resp.Items[i]
		}
	}
	switch {
	case total == 0:
		c.Status = StatusSkip
		c.Detail = "工具白名单里没有 agent 类条目，无从判定"
	case len(installed) == 0:
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("一个 AI agent 都没装：白名单里 %d 个常见 agent 一个都没找到，这台工作站暂时没有可指挥的 agent", total)
		c.Fix = &Fix{Summary: "先装最常用的一条（大多靠 npm，node 装不上时按官方文档来），装完再按需加别的"}
		// toolchain 的 hint 里混着「见 X 官方文档」这类散文：只有真像命令才放进 command。
		if firstMissing != nil && looksLikeCommand(firstMissing.Hint) {
			c.Fix.Command = strings.TrimSpace(firstMissing.Hint)
		}
	case missing == 0:
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("白名单里 %d 个 AI agent 都装了（%s）", total, strings.Join(installed, " / "))
	default:
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("已装 %d 个 AI agent（%s），%d 个常见 agent 没装", len(installed), strings.Join(installed, " / "), missing)
	}
	return c
}

// ---------- config 组 ----------

// checkToken 只看「监听地址是否回环」+「有没有 token」，不猜代理：
// daemon 只能按来源 IP 判断，前置反代之后所有来源都是回环，token 才是第二道门。
func (e environment) checkToken(cfg settings.Config) Check {
	c := Check{ID: "token", Group: GroupConfig, Title: "访问令牌（跨机访问必需）"}
	hasToken := strings.TrimSpace(cfg.Token) != ""
	switch {
	case hasToken && e.loopback:
		c.Status = StatusOK
		c.Detail = "已设置 token：除 /api/health 外都要 Authorization: Bearer；监听回环，对外请走本机反向代理——反代时来源 IP 也是回环，token 才是第二道门；请确认反代转发了 X-Forwarded-For：不转发时「只允许本机」的动作门会失效，token 是唯一防线"
	case hasToken:
		c.Status = StatusOK
		c.Detail = "已设置 token：跨机请求需要 Authorization: Bearer；注意前置反代时来源 IP 也是回环，鉴权别只靠来源 IP 判断"
	case e.loopback:
		// 回环 + 无 token：直连确实只有本机，但本仓推荐的部署就是本机反代，
		// 那时来源 IP 全是回环，token 是唯一一道门——不能在这里给「放心」的结论。
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("没有 token：本机直连是安全的，但前面挂了反向代理 / Docker 网桥 / 内网穿透时，来源 IP 都会是回环，那时 token 就是唯一一道门（%s）；反代请确认转发 X-Forwarded-For，否则「只允许本机」的动作门也会一起失效", e.listenAddr)
		c.Fix = tokenFix()
	default:
		// 非回环 + 无 token：直连会被挡成 403，但凡有本机反代就是对外零鉴权。
		c.Status = StatusFail
		c.Detail = fmt.Sprintf("监听 %s 且没有设置 token：daemon 只看来源 IP，同网段直连会被挡成 403；但前面挂了本机反向代理时来源就是回环、会被放行，对外等于零鉴权。设 token，或改回 127.0.0.1 监听", e.listenAddr)
		c.Fix = tokenFix()
	}
	return c
}

func tokenFix() *Fix {
	return &Fix{
		Summary: "生成一个随机令牌写进 config.json 的 token 字段，然后重启 daemon",
		Command: "head -c16 /dev/urandom | base64",
	}
}

// looksLikeCommand 判断 toolchain 的 hint 能不能直接当命令给用户：
// 必须是纯 ASCII 的一行，且以常见安装命令开头（白名单里的 hint 有「见 X 官方文档」这类散文）。
func looksLikeCommand(hint string) bool {
	h := strings.TrimSpace(hint)
	if h == "" || strings.ContainsAny(h, "\n") {
		return false
	}
	for _, r := range h {
		if r > 127 {
			return false // 中文一律按说明处理，不放进可复制的命令
		}
	}
	switch strings.Fields(h)[0] {
	case "npm", "npx", "pnpm", "yarn", "pip", "pip3", "pipx", "uv", "curl", "wget",
		"brew", "apt", "apt-get", "pacman", "dnf", "zypper", "apk", "cargo", "go", "sudo":
		return true
	}
	return false
}

func (e environment) checkListenAddr(cfg settings.Config) Check {
	c := Check{ID: "listen-addr", Group: GroupConfig, Title: "监听地址收敛到回环"}
	switch {
	case e.loopback:
		c.Status = StatusOK
		c.Detail = fmt.Sprintf("监听 %s：只有本机能访问，跨机访问走本机反向代理", e.listenAddr)
	case e.allIfaces:
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("监听 %s：所有网卡都能连到 daemon，只应在前置了反向代理或内网防火墙时这样开", e.listenAddr)
		c.Fix = &Fix{Summary: "改回 127.0.0.1:7777，对外交给本机反向代理；确需直连内网时至少配有 token 与防火墙"}
	default:
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("监听 %s：绑定在非回环地址上，只应在前置了反向代理或内网防火墙时这样开", e.listenAddr)
		c.Fix = &Fix{Summary: "改回 127.0.0.1:7777，对外交给本机反向代理；确需直连内网时至少配有 token 与防火墙"}
	}
	return c
}

func (e environment) checkServices(cfg settings.Config, p Probes) Check {
	c := Check{ID: "services", Group: GroupConfig, Title: "服务清单已配置"}
	raw := strings.TrimSpace(cfg.ServicesPath)
	if raw == "" {
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("未配置 servicesPath：实际读默认路径 %s，文件不存在时自动发现本机服务兜底（source=discovered）——但你可能以为已经配好了", cfg.ManifestPath())
		c.Fix = &Fix{Summary: "在清单编辑器里保存一次（会写到默认路径），或把 servicesPath 指到已有清单"}
		return c
	}
	b, err := p.ReadFile(raw)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("servicesPath 指向 %s，但文件不存在：现在靠自动发现本机服务兜底", raw)
		c.Fix = &Fix{Summary: "在清单编辑器里保存一次（会写到这里），或把 servicesPath 改成实际存在的清单"}
		return c
	case err != nil:
		c.Status = StatusFail
		c.Detail = fmt.Sprintf("servicesPath 指向 %s，但读不出来：%v", raw, err)
		c.Fix = &Fix{Summary: "检查该文件的权限与路径；拿不准就先在清单编辑器里保存一次，让它写回一个合法文件"}
		return c
	}
	svcs, err := manifest.Parse(b)
	if err != nil {
		c.Status = StatusFail
		c.Detail = fmt.Sprintf("清单 %s 解析失败：%v（会退回自动发现，你配的条目等于没生效）", raw, err)
		c.Fix = &Fix{Summary: "在清单编辑器里保存一次会写回合法 JSON；改不动先把文件移走，回到自动发现兜底"}
		return c
	}
	if len(svcs) == 0 {
		c.Status = StatusWarn
		c.Detail = fmt.Sprintf("清单 %s 是合法 JSON，但里面 0 条服务：界面会是空的", raw)
		return c
	}
	c.Status = StatusOK
	c.Detail = fmt.Sprintf("清单 %s 里有 %d 条服务", raw, len(svcs))
	return c
}

func (e environment) checkSelftest(cfg settings.Config, p Probes) Check {
	c := Check{ID: "selftest", Group: GroupConfig, Title: "自检命令已配置"}
	bin := strings.TrimSpace(cfg.SelftestBin)
	if bin == "" {
		c.Status = StatusSkip
		c.Detail = "未配置 selftestBin：/api/selftest 会跑内置四项（磁盘水位、内存水位、SSH 存活、容器运行时），够用但不是你自己的检查"
		return c
	}
	path := bin
	if !strings.ContainsRune(bin, '/') {
		found, err := p.LookPath(bin)
		if err != nil || found == "" {
			c.Status = StatusFail
			c.Detail = fmt.Sprintf("配置了 selftestBin=%s，但 PATH 里找不到它", bin)
			c.Fix = &Fix{Summary: "把 selftestBin 改成自检命令的绝对路径，或留空改用内置四项"}
			return c
		}
		path = found
	}
	fi, err := p.Stat(path)
	switch {
	case err != nil:
		c.Status = StatusFail
		c.Detail = fmt.Sprintf("配置了 selftestBin=%s，但文件不存在（%s）", bin, path)
		c.Fix = &Fix{Summary: "把 selftestBin 改成自检命令的绝对路径，或留空改用内置四项"}
		return c
	case fi.IsDir():
		c.Status = StatusFail
		c.Detail = fmt.Sprintf("selftestBin=%s 是目录，不是可执行文件", path)
		return c
	case fi.Mode().Perm()&0o111 == 0:
		c.Status = StatusFail
		c.Detail = fmt.Sprintf("selftestBin=%s 没有可执行权限", path)
		c.Fix = &Fix{Summary: "给自检命令加可执行权限，或改配置指向正确的文件", Command: "chmod +x " + path}
		return c
	}
	args := cfg.SelftestArgs
	if len(args) == 0 {
		args = []string{"--json"}
	}
	c.Status = StatusOK
	c.Detail = fmt.Sprintf("自检命令 %s 可执行，参数 %s", path, strings.Join(args, " "))
	return c
}

// ---------- config 组：提权规则（第 15 条） ----------

// checkSudoRule 核对用户装的那份 sudoers 片段：
//
//   - 没装 → skip（没装就是没装，不是故障）；
//   - 已装且与当前生成的一致、sudo -n -l 里只有我们那几条命令 → ok；
//   - 比需要的更宽（ALL / 通配 / 多出别的命令）→ warn，并列出多出来的部分；
//   - 文件在但内容与当前生成的不同（手改过 / 二进制路径或主机名变了）→ warn。
//
// 数据来源只有两个：规则文件本身（以 root 跑 daemon 时可读，0440 root:root 时读不到）
// 与 `sudo -n -l`（唯一允许的子进程，参数固定）。
func (e environment) checkSudoRule(p Probes) Check {
	c := Check{ID: "sudo-rule", Group: GroupConfig, Title: "提权规则（sudoers 片段）"}
	if p.SudoRule == nil || p.SudoList == nil {
		c.Status = StatusSkip
		c.Code = "missing"
		c.Detail = "没有接上提权规则检查器：无法核对 sudoers 片段"
		return c
	}
	want, ok := p.SudoRule()
	if !ok || len(want.Commands) == 0 {
		c.Status = StatusSkip
		c.Code = "missing"
		c.Detail = "生成不出提权规则（认不出发行版或命令解析不到绝对路径）：没有可授权的固定命令"
		return c
	}

	fileExists := false
	if fi, err := p.Stat(want.Path); err == nil && fi != nil {
		fileExists = true
	}
	// 以 root 跑 daemon 时文件可读：逐字节比对，这是最硬的结论。
	if fileExists {
		if b, readErr := p.ReadFile(want.Path); readErr == nil {
			if string(b) == want.Content {
				c.Status = StatusOK
				c.Code = "installed"
				c.Detail = "提权规则已装且与当前生成一致：" + want.Path + "（sha256 " + shortSHA(want.SHA256) + "）"
				return c
			}
			c.Status = StatusWarn
			c.Code = "stale"
			c.Detail = "提权规则内容与当前生成的不同（二进制路径 / 主机名 / 命令变过？）：" + want.Path +
				"，请重新生成（动作 enable.privileged），或 sudo visudo -c 自查"
			return c
		}
	}

	out, listErr := p.SudoList()
	grant := parseSudoGrant(string(out), want.Alias)
	expected := map[string]bool{}
	for _, cmd := range want.Commands {
		expected[cmd] = true
	}

	// 判定顺序：整机免密 → 我们的别名（精确）→ 多出来的条目 → 缺条目 → 完全一致。
	//
	// 说明：`sudo -n -l` 会把机器上**所有**免密条目都列出来（发行版/用户以前装过的
	// 各色 NOPASSWD 规则），所以我们只能按「有没有我们的、有没有多出来的」判断，
	// 并在 detail 里明说哪些条目可能与这份规则无关。
	extras, wildcardCovering := extrasBeyond(grant, expected)
	missing := missingCommands(grant, want.Commands)

	switch {
	case grant.all:
		// 这台机器本来就有整机免密 root：本前提不存在（skip），但要把 code 说成 wider，
		// 免得动作目录把它当成「规则已装」。也不压 ready —— 这条 warn 按建议做也消不掉。
		detail := "本机用户本来就有整机免密 root（sudo -n -l 里有 NOPASSWD: ALL）：这份窄规则不会增加任何限制，可以跳过"
		if others := len(grant.commands) + len(grant.wildcard); others > 0 {
			detail += "；另有 " + strconv.Itoa(others) + " 条免密条目"
		}
		c.Status = StatusSkip
		c.Code = "wider"
		c.Detail = detail
		c.Fix = &Fix{Summary: "不需要处理：本机已有整机免密 root，最小规则没有额外价值；想让它真正起作用，得先把那条 NOPASSWD: ALL 从 sudoers 里删掉（那是另一件事）"}
	case grant.alias:
		c.Status = StatusOK
		c.Code = "installed"
		c.Detail = "提权规则已装（" + want.Path + "，sha256 " + shortSHA(want.SHA256) + "）：sudo -n 只允许 " +
			strconv.Itoa(len(want.Commands)) + " 条固定命令"
	case len(wildcardCovering) > 0:
		c.Status = StatusWarn
		c.Code = "wider"
		c.Detail = "提权规则比需要的更宽：多出 " + strings.Join(limitList(wildcardCovering), "、") +
			"（通配覆盖了本规则要的命令）；请只保留 " + want.Path + " 里那几条固定命令"
		c.Fix = &Fix{Summary: "把 /etc/sudoers.d/ 里多余的通配免密条目删掉或收窄，只留项目那几条固定命令；不打算收窄就忽略本项（不影响四个动作可用）"}
	case len(extras) > 0:
		c.Status = StatusWarn
		c.Code = "wider"
		c.Detail = "提权规则比需要的更宽：多出 " + strings.Join(limitList(extras), "、") +
			"；请只保留 " + want.Path + " 里那几条固定命令（多出来的也可能是本机以前装的其它免密规则，核对后再决定）"
		c.Fix = &Fix{Summary: "核对上面多出来的免密条目：与本项目无关就删掉/收窄；确认是自己要的权限就忽略本项（不影响四个动作可用）"}
	case fileExists && len(grant.commands) == 0 && len(grant.wildcard) == 0:
		c.Status = StatusWarn
		c.Code = "stale"
		c.Detail = "规则文件存在但 sudo -n -l 里看不到生效的 NOPASSWD 规则" + sudoListHint(listErr) +
			"：主机名 / 用户名可能变了，请重新生成"
	case len(missing) > 0 && fileExists:
		c.Status = StatusWarn
		c.Code = "stale"
		c.Detail = "提权规则与当前生成的不一致：缺 " + strings.Join(limitList(missing), "、") +
			"；主机名 / 二进制路径可能变了，请重新生成（动作 enable.privileged）"
	case len(missing) > 0:
		c.Status = StatusSkip
		c.Code = "missing"
		c.Detail = "没有提权规则：sudo -n 里看不到 " + strings.Join(limitList(missing), "、") +
			"；装包与开机自启只能手工执行（动作 enable.privileged 会生成那份片段）"
	case sameCommandSet(grant.commands, expected):
		c.Status = StatusOK
		c.Code = "installed"
		c.Detail = "提权规则已装（" + want.Path + "，sha256 " + shortSHA(want.SHA256) + "）：sudo -n 只允许 " +
			strconv.Itoa(len(want.Commands)) + " 条固定命令"
	case fileExists:
		c.Status = StatusWarn
		c.Code = "stale"
		c.Detail = "规则文件存在，但当前生成的内容一条都不在 sudo -n 的免密列表里：主机名 / 用户名 / 二进制路径变过，请重新生成"
	default:
		c.Status = StatusSkip
		c.Code = "missing"
		c.Detail = "没有提权规则：sudo -n 仍然需要密码，装包与开机自启只能手工执行" + sudoListHint(listErr) +
			"（动作 enable.privileged 会生成那份片段）"
	}
	return c
}

// extrasBeyond 返回「多出来的」条目：不是我们要的命令，以及覆盖了我们命令的通配条目。
func extrasBeyond(grant sudoGrant, expected map[string]bool) (extras, wildcardCovering []string) {
	seen := map[string]bool{}
	for _, cmd := range grant.commands {
		if expected[cmd] || seen[cmd] {
			continue
		}
		seen[cmd] = true
		extras = append(extras, cmd)
	}
	for _, pattern := range grant.wildcard {
		if !strings.Contains(pattern, "*") {
			// 含 ALL 之类（非通配）的条目：单独算「多出来」
			if !seen[pattern] {
				seen[pattern] = true
				extras = append(extras, pattern)
			}
			continue
		}
		prefix := strings.TrimSuffix(pattern, "*")
		for want := range expected {
			if strings.HasPrefix(want, prefix) {
				wildcardCovering = append(wildcardCovering, pattern)
				break
			}
		}
	}
	return extras, wildcardCovering
}

// missingCommands 返回「我们的命令里，sudo -l 既没列出来、也没被通配覆盖的」。
func missingCommands(grant sudoGrant, wantCommands []string) []string {
	granted := map[string]bool{}
	for _, cmd := range grant.commands {
		granted[cmd] = true
	}
	var missing []string
	for _, cmd := range wantCommands {
		if granted[cmd] {
			continue
		}
		covered := false
		for _, pattern := range grant.wildcard {
			if prefix := strings.TrimSuffix(pattern, "*"); strings.Contains(pattern, "*") &&
				strings.HasPrefix(cmd, prefix) {
				covered = true
				break
			}
		}
		if !covered {
			missing = append(missing, cmd)
		}
	}
	return missing
}

// sudoGrant 是 `sudo -n -l` 输出里解析出来的 NOPASSWD 授权。
type sudoGrant struct {
	alias    bool     // 输出里直接出现了我们的 Cmnd_Alias 名
	all      bool     // NOPASSWD: ALL 之类
	commands []string // 绝对路径命令（含参数）
	wildcard []string // 含通配的条目
}

// parseSudoGrant 只关心 NOPASSWD 条目：带密码的既有 sudo 权限（发行版默认的
// 「sudo 组 ALL」）不在本检查的判定范围内，否则每台正常主机都会误报「更宽」。
//
// 先做折行合并：sudo 会按终端宽度把长命令列表折成多行（续行缩进更深、续行里没有
// "NOPASSWD:" 标记）。不合并就会把「已经装好的规则」判成只认出两条 → skip/missing，
// 用户按提示装完仍然不行（复审实测的 B11）。
func parseSudoGrant(out, alias string) sudoGrant {
	var g sudoGrant
	const marker = "NOPASSWD:"
	for _, line := range joinSudoLines(out) {
		idx := strings.Index(line, marker)
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(line[idx+len(marker):])
		for _, item := range strings.Split(rest, ",") {
			item = strings.TrimSpace(item)
			switch {
			case item == "":
			case alias != "" && item == alias:
				g.alias = true
			case item == "ALL":
				g.all = true
			case strings.Contains(item, "*"):
				g.wildcard = append(g.wildcard, item)
			case strings.Contains(item, "ALL"):
				g.wildcard = append(g.wildcard, item)
			default:
				g.commands = append(g.commands, item)
			}
		}
	}
	return g
}

// joinSudoLines 把 sudo -l 的折行还原成逻辑行。
//
// 规则：sudo 把「(runas) 命令列表」排在 4 个空格，把折行的续行排在 8 个空格；
// 部分发行版/终端宽度下续行也可能只有 4 个空格——所以再加一条：上一行是 NOPASSWD
// 条目且以逗号结尾时，任何缩进行都算续行。
func joinSudoLines(out string) []string {
	var logical []string
	for _, raw := range strings.Split(out, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if len(logical) > 0 && isSudoContinuation(raw, logical[len(logical)-1]) {
			logical[len(logical)-1] += " " + strings.TrimSpace(raw)
			continue
		}
		logical = append(logical, raw)
	}
	return logical
}

// isSudoContinuation 判断这一行是不是上一条权限条目的折行续行。
func isSudoContinuation(line, prev string) bool {
	indent := 0
	for _, r := range line {
		if r != ' ' && r != '\t' {
			break
		}
		indent++
	}
	if indent == 0 {
		return false
	}
	// 续行比条目行更深（sudo 常规是 8 空格 vs 4 空格）。
	if indent >= 8 {
		return true
	}
	// 兜底：上一行是 NOPASSWD 条目且以逗号结尾（说明列表没结束）。
	return strings.Contains(prev, "NOPASSWD:") && strings.HasSuffix(strings.TrimSpace(prev), ",")
}

// sameCommandSet 判断 sudo -l 里展开出来的命令集合与我们要的完全一致。
func sameCommandSet(got []string, expected map[string]bool) bool {
	seen := map[string]bool{}
	for _, cmd := range got {
		if !expected[cmd] {
			return false
		}
		seen[cmd] = true
	}
	return len(seen) == len(expected)
}

// diffCommands 返回「多出来的」与「缺的」命令（各自去重）。
func diffCommands(got []string, expected map[string]bool, wantList []string) (extra, missing []string) {
	gotSet := map[string]bool{}
	var extras []string
	for _, cmd := range got {
		if gotSet[cmd] {
			continue
		}
		gotSet[cmd] = true
		if !expected[cmd] {
			extras = append(extras, cmd)
		}
	}
	for _, cmd := range wantList {
		if !gotSet[cmd] {
			missing = append(missing, cmd)
		}
	}
	return extras, missing
}

func sudoListHint(err error) string {
	if err == nil {
		return "（sudo -n -l 能看到权限，但没有 NOPASSWD 条目）"
	}
	return "（sudo -n -l 失败：" + strings.TrimSpace(err.Error()) + "）"
}

func shortSHA(s string) string {
	if len(s) > 16 {
		return s[:16] + "…"
	}
	return s
}

// limitList 只列前 3 条，避免 detail 变成一屏。
func limitList(items []string) []string {
	if len(items) <= 3 {
		return items
	}
	return append(append([]string{}, items[:3]...), "…（共 "+strconv.Itoa(len(items))+" 条）")
}
