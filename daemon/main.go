// ai-stationd — AI Station Desktop 的 Linux 轻量守护进程。
//
// 只做只读采集与白名单探活：不暴露任意 shell 执行。
// 接口契约见 docs/API-CONTRACT.md；配置见 docs/CONFIG.md，或跑 `ai-stationd --init` 生成模板。
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ai-station-desktop/daemon/internal/actions"
	"ai-station-desktop/daemon/internal/apply"
	"ai-station-desktop/daemon/internal/doctor"
	"ai-station-desktop/daemon/internal/execute"
	"ai-station-desktop/daemon/internal/links"
	"ai-station-desktop/daemon/internal/manifest"
	"ai-station-desktop/daemon/internal/probe"
	"ai-station-desktop/daemon/internal/selftest"
	"ai-station-desktop/daemon/internal/services"
	"ai-station-desktop/daemon/internal/settings"
	"ai-station-desktop/daemon/internal/stack"
	"ai-station-desktop/daemon/internal/sysinfo"
	"ai-station-desktop/daemon/internal/toolchain"
	"ai-station-desktop/daemon/internal/wireguard"
)

// version 由发版流水线用 -ldflags "-X main.version=<tag>" 注入；
// 本地 go build 不注入时回落构建信息，最终显示 dev（不谎报版本）。
var version = "dev"

func buildVersion() string {
	if version != "" && version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := bi.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "dev"
}

func main() {
	// 子命令：装配（plan / status 只读，apply 真的装）。放在 flag 解析之前，
	// 避免和 daemon 的启动参数混在一起。
	//
	// apply 单独分发是因为它要 import package stack（拿配方与计划），而 package stack
	// 不能再 import apply（会成环）——所以「谁分发谁」放在这里，两个包都保持单向依赖。
	if len(os.Args) > 1 && os.Args[1] == "stack" {
		if len(os.Args) > 2 && os.Args[2] == "apply" {
			os.Exit(apply.RunCLI(os.Args[3:], os.Stdout, os.Stderr))
		}
		os.Exit(stack.RunCLI(os.Args[2:], os.Stdout, os.Stderr))
	}

	var (
		addrFlag    = flag.String("addr", "", "监听地址，覆盖配置文件（默认 127.0.0.1:7777）")
		configFlag  = flag.String("config", "", "配置文件路径（默认 $AI_STATION_CONFIG 或 ~/.config/ai-station/config.json）")
		initFlag    = flag.Bool("init", false, "生成配置文件模板后退出")
		printVer    = flag.Bool("version", false, "输出版本号后退出")
		printConfig = flag.Bool("print-config", false, "打印生效配置（token 打码）后退出")
	)
	flag.Parse()

	if *printVer {
		fmt.Fprintf(os.Stdout, "ai-stationd %s\n", buildVersion())
		return
	}

	if *initFlag {
		dir := ""
		if *configFlag != "" {
			dir = dirOf(*configFlag)
		}
		cfgPath, linksPath, created, err := settings.Init(dir)
		if err != nil {
			log.Fatalf("生成配置失败: %v", err)
		}
		if len(created) == 0 {
			fmt.Fprintf(os.Stdout, "配置已存在，未覆盖：\n  %s\n  %s\n", cfgPath, linksPath)
			return
		}
		fmt.Fprintf(os.Stdout, "已生成：\n  %s\n  %s\n\n下一步：\n"+
			"  1. 编辑上面的 config.json：填 servicesPath / selftestBin / token\n"+
			"  2. 启动：ai-stationd --config %s\n"+
			"  3. 探活：curl -s 127.0.0.1:7777/api/health\n", cfgPath, linksPath, cfgPath)
		return
	}

	cfg, err := settings.Load(*configFlag)
	if err != nil {
		log.Fatalf("配置错误: %v", err)
	}
	if *addrFlag != "" {
		cfg.Addr = *addrFlag
	}
	for _, w := range cfg.Warnings {
		log.Printf("提示：%s", w)
	}
	if cfg.ServicesPath == "" {
		log.Printf("提示：未配置 servicesPath，服务清单用默认路径 %s（界面保存会写到这里；文件不存在时自动发现本机服务）", cfg.ManifestPath())
	}
	if !cfg.HasSelftest() {
		log.Printf("提示：未配置 selftestBin，/api/selftest 会返回「未配置」而不是报错")
	}
	if *printConfig {
		masked := cfg
		masked.Token = maskToken(cfg.Token)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(masked)
		return
	}

	srv := newServer(cfg)
	logSudoRuleSummary()
	// 红线 5：每个动作都必须有一条能在体检里查到的依据，否则进程不该起来。
	if err := srv.acts.SelfCheck(); err != nil {
		log.Fatalf("动作目录自检失败: %v", err)
	}
	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		// 动作总预算 300 秒（契约 §11），写超时必须比它宽，否则长动作会被
		// http.Server 提前掐断，前端只能看到连接被关掉。320 = 300 预算 + 20 秒余量。
		WriteTimeout: 320 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	log.Printf("ai-stationd %s 监听 %s（token=%s，配置=%s）", buildVersion(), cfg.Addr, maskToken(cfg.Token), displayPath(cfg.Path))

	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("监听失败: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	log.Print("收到退出信号，正在关闭…")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	srv.Close()
}

func dirOf(path string) string {
	if i := strings.LastIndexByte(path, '/'); i > 0 {
		return path[:i]
	}
	return "."
}

func displayPath(p string) string {
	if p == "" {
		return "内置默认值"
	}
	return p
}

func maskToken(t string) string {
	if t == "" {
		return "未设置（仅本机回环可访问）"
	}
	if len(t) <= 4 {
		return "***"
	}
	return t[:2] + "***"
}

// server 持有所有采集器，handler 只是薄薄一层。
type server struct {
	cfg      settings.Config
	sampler  *sysinfo.Sampler
	svc      *services.Loader
	ops      *services.Ops
	tools    *toolchain.Scanner
	wg       *wireguard.Reader
	selfTest *selftest.Runner
	links    *links.Store
	man      *manifest.Store
	doctor   *doctor.Checker
	// acts 是受控执行面（契约 §11）：argv 编译在二进制里，id 只做枚举查表。
	acts *actions.Service
	// stack 是装配的只读面（契约 §13）：plan 纯计算，status 探测并带 10 秒缓存。
	stack *stack.Service
	// stackLoader 默认 nil = 用 stack.Load 读配方；测试用它注入「一个档位都没有」这类状态。
	stackLoader func(dirs ...string) (*stack.Set, error)
}

func newServer(cfg settings.Config) *server {
	sampler := sysinfo.NewSampler()
	sampler.Start()
	manifestPath := cfg.ManifestPath()
	loader := &services.Loader{
		Path:         manifestPath,
		Runner:       services.ExecRunner{},
		Prober:       probe.Prober{},
		ProbeTimeout: 700 * time.Millisecond,
		CacheTTL:     3 * time.Second,
		Discover:     &services.Discoverer{},
	}
	tools := &toolchain.Scanner{}
	s := &server{
		cfg:      cfg,
		sampler:  sampler,
		svc:      loader,
		ops:      &services.Ops{Loader: loader},
		wg:       &wireguard.Reader{Iface: cfg.WGInterface, Dumper: wireguard.ExecDumper{}, Names: cfg.WGPeerNames},
		selfTest: &selftest.Runner{Bin: cfg.SelftestBin, Args: cfg.SelftestArgs, Timeout: cfg.SelftestTimeoutDuration()},
		links:    &links.Store{Path: cfg.LinksPath},
		man:      &manifest.Store{Path: manifestPath},
		tools:    tools,
		doctor:   newDoctorChecker(cfg, tools),
		// 装配面：探测器走生产实现（PATH / systemctl / docker / 回环端口 / 固定 argv）。
		stack: stack.NewService(nil),
	}
	// server 自己就是动作目录的体检来源：目录读缓存结论，执行后用 Recheck 重探。
	s.acts = actions.New(cfg, s, nil)
	s.acts.LogPath = filepath.Join(cfg.Dir(), "actions.log")
	return s
}

// Close 释放后台采样。
func (s *server) Close() { s.sampler.Stop() }

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/services", s.handleServices)
	mux.HandleFunc("GET /api/tools", s.handleTools)
	mux.HandleFunc("GET /api/doctor", s.handleDoctor)
	mux.HandleFunc("GET /api/stack", s.handleStackPlan)
	mux.HandleFunc("GET /api/stack/status", s.handleStackStatus)
	mux.HandleFunc("GET /api/actions", s.handleActions)
	mux.HandleFunc("POST /api/actions/{id}/run", s.handleActionRun)
	mux.HandleFunc("GET /api/wireguard", s.handleWireguard)
	mux.HandleFunc("GET /api/selftest", s.handleSelftestGet)
	mux.HandleFunc("POST /api/selftest/run", s.handleSelftestRun)
	mux.HandleFunc("GET /api/services/{id}/logs", s.handleServiceLogs)
	mux.HandleFunc("POST /api/services/{id}/restart", s.handleServiceRestart)
	mux.HandleFunc("GET /api/links", s.handleLinksGet)
	mux.HandleFunc("PUT /api/links", s.handleLinksPut)
	mux.HandleFunc("GET /api/manifest", s.handleManifestGet)
	mux.HandleFunc("PUT /api/manifest", s.handleManifestPut)
	// 顺序：CORS（处理预检）→ 跨站守卫（所有非 GET/HEAD）→ 鉴权 → 路由。
	// 守卫放在鉴权之前：跨站请求无论带不带 token 都先被拒，也不会泄露「token 对不对」。
	return s.cors(s.sameOriginGuard(s.auth(mux)))
}

// ---------- 中间件 ----------

// sameOriginGuard 是契约 §12 的跨站守卫：**所有非 GET/HEAD 请求**都要过。
//
// 判据按顺序（重点是别误伤正常客户端）：
//  1. **有 body** 才要求 Content-Type: application/json（否则 415）。桌面端的
//     runSelftest / restartService 都是无 body 的 POST，不能因为没带类型就被挡；
//  2. Sec-Fetch-Site 存在时只允许 same-origin / none，cross-site / same-site → 403；
//  3. Origin 存在时：null → 403；与请求自身 scheme://host 相同 → 放行（同源，不需要配置）；
//     在 allowedOrigins 里 → 放行；其余 → 403。Origin 缺失（curl / 桌面端）→ 放行。
//
// GET/HEAD 不动：读接口没有副作用，预检与探活也依赖它们。
func (s *server) sameOriginGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		// 1) 只有真的带 body 才要求 JSON：跨站页面的「简单请求」一定带 body 且类型不是 JSON。
		if hasRequestBody(r) {
			if err := requireJSONContentType(r); err != nil {
				writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{
					"error":  err.Error(),
					"detail": "带请求体的改状态接口只接受 Content-Type: application/json；跨站表单/简单请求一律 415。",
				})
				return
			}
		}
		// 2) 浏览器新版本一定会带 Sec-Fetch-Site。
		if site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); site != "" {
			switch site {
			case "same-origin", "none":
			default:
				writeJSON(w, http.StatusForbidden, map[string]string{
					"error":  "Sec-Fetch-Site 是 " + truncateHeader(site) + "：跨站页面不能触发改状态的请求",
					"detail": "只接受同源页面（same-origin）或原生客户端（none / 无此头）的请求。",
				})
				return
			}
		}
		// 3) Origin：同源放行（反代 / Web 预览不需要额外配置），其余看白名单。
		for _, origin := range r.Header.Values("Origin") {
			origin = strings.TrimSpace(origin)
			if origin == "" {
				continue
			}
			if err := s.checkOrigin(r, origin); err != nil {
				writeJSON(w, http.StatusForbidden, map[string]string{
					"error":  err.Error(),
					"detail": "同源页面、allowedOrigins 里的来源，以及不带 Origin 的原生客户端（curl / 桌面端）才允许改状态。",
				})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hasRequestBody 判断这次请求有没有请求体。
// ContentLength > 0 或未知（chunked 的 -1）都算有；nil / http.NoBody / 0 算没有。
func hasRequestBody(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	return r.ContentLength != 0
}

// checkOrigin 判一个 Origin 值能不能过。
func (s *server) checkOrigin(r *http.Request, origin string) error {
	if strings.EqualFold(origin, "null") {
		return errors.New("Origin 是 null（沙箱 iframe）：不允许")
	}
	for _, allowed := range s.cfg.AllowedOrigins {
		if sameOriginValue(allowed, origin) {
			return nil
		}
	}
	if sameOriginAsRequest(r, origin) {
		return nil
	}
	return errors.New("Origin 不被允许：" + truncateHeader(origin))
}

// sameOriginValue 比较两个 Origin 字符串（忽略大小写与尾部斜杠）。
func sameOriginValue(a, b string) bool {
	norm := func(v string) string {
		return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(v), "/"))
	}
	a, b = norm(a), norm(b)
	return a != "" && a == b
}

// sameOriginAsRequest 判断 Origin 是否就是请求自身的 scheme://host（含端口）。
//
// 这样「同源网页 + 反代 / Web 预览」不需要把域名抄进 allowedOrigins 也能改状态；
// 跨站页面拿不到这个 Origin（浏览器不允许 JS 伪造 Origin）。
func sameOriginAsRequest(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Path != "" && u.Path != "/" {
		return false // Origin 不该带路径
	}
	if !strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) {
		return false
	}
	// scheme 能确定时必须一致：直连看 TLS，反代看 X-Forwarded-Proto。
	if scheme, known := requestScheme(r); known {
		return strings.EqualFold(u.Scheme, scheme)
	}
	return true
}

// requestScheme 判断浏览器看到的 scheme；判断不了时 known=false（例如普通 HTTP 直连又没转发头）。
func requestScheme(r *http.Request) (string, bool) {
	if r.TLS != nil {
		return "https", true
	}
	if v := r.Header.Get("X-Forwarded-Proto"); v != "" {
		first := strings.ToLower(strings.TrimSpace(strings.Split(v, ",")[0]))
		if first == "http" || first == "https" {
			return first, true
		}
	}
	return "", false
}

// auth：设置 Token 时只认 Bearer；未设置时只允许回环地址访问（契约要求）。
func (s *server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}
		if s.cfg.Token == "" {
			if !isLoopback(r.RemoteAddr) {
				writeErr(w, http.StatusForbidden, "未设置 token，只允许本机回环访问；请编辑配置文件并重启")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		// 先分两种 401，排查时才分得清是「没带」还是「带错了」：
		// 请求头里压根没有 Bearer → 告诉他怎么带；带了但内容不对 → 只说无效。
		authz := r.Header.Get("Authorization")
		if !strings.HasPrefix(authz, "Bearer ") {
			writeErr(w, http.StatusUnauthorized, "这个接口需要 Bearer Token（请求头 `Authorization: Bearer <token>`）")
			return
		}
		got := strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.Token)) != 1 {
			writeErr(w, http.StatusUnauthorized, "Bearer Token 无效")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// cors：默认不开放任何跨域来源（同源反代部署不需要 CORS）。
// 只有配置里显式列出的 Origin 才会拿到 CORS 头。
func (s *server) cors(next http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range s.cfg.AllowedOrigins {
		allowed[o] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && allowed[origin] {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Vary", "Origin")
			h.Set("Access-Control-Allow-Methods", "GET, PUT, POST, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			h.Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

// ---------- handlers ----------

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"version":   buildVersion(),
		"hostname":  sysinfo.Hostname(),
		"uptimeSec": sysinfo.UptimeSec(),
	})
}

func (s *server) handleOverview(w http.ResponseWriter, r *http.Request) {
	svcResp := s.svc.Get()
	total, healthy := services.Healthy(svcResp)

	passed, stTotal := 0, 0
	if cached, ok := s.selfTest.Cached(); ok {
		passed = cached.Passed
		stTotal = len(cached.Cases)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"hostname":  sysinfo.Hostname(),
		"uptimeSec": sysinfo.UptimeSec(),
		"cpu":       sysinfo.CPUInfo(s.sampler),
		"memory":    sysinfo.MemoryInfo(),
		"disks":     sysinfo.Disks(s.cfg.DiskMounts),
		"summary": map[string]int{
			"servicesTotal":   total,
			"servicesHealthy": healthy,
			"selftestPassed":  passed,
			"selftestTotal":   stTotal,
		},
	})
}

func (s *server) handleServices(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.Get())
}

// handleServiceLogs 返回白名单服务（=清单内）的最近日志，行数上限 200。
func (s *server) handleServiceLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	lines := 50
	if v := r.URL.Query().Get("lines"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			lines = n
		}
	}
	item, out, err := s.ops.Logs(r.Context(), id, lines)
	switch {
	case errors.Is(err, services.ErrNotFound):
		writeErr(w, http.StatusNotFound, "服务不在清单内："+id)
		return
	case err != nil && errors.Is(err, services.ErrUnavailable):
		writeJSON(w, http.StatusOK, map[string]any{
			"id": item.ID, "lines": []string{}, "available": false, "reason": err.Error(),
		})
		return
	case err != nil && len(out) == 0:
		writeJSON(w, http.StatusOK, map[string]any{
			"id": item.ID, "lines": []string{}, "available": false, "reason": "读不到日志：" + err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": item.ID, "lines": out, "available": true})
}

// handleServiceRestart 只重启清单内、且不在黑名单里的服务。
func (s *server) handleServiceRestart(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	item, err := s.ops.Restart(r.Context(), id)
	switch {
	case errors.Is(err, services.ErrNotFound):
		writeErr(w, http.StatusNotFound, "服务不在清单内："+id)
		return
	case errors.Is(err, services.ErrForbidden):
		writeErr(w, http.StatusForbidden, err.Error())
		return
	case errors.Is(err, services.ErrUnavailable):
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "id": item.ID, "available": false, "reason": err.Error()})
		return
	case err != nil:
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "id": item.ID, "reason": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": item.ID})
}

// handleTools 返回白名单 AI 工具的就绪情况（装了没、什么版本）。
func (s *server) handleTools(w http.ResponseWriter, r *http.Request) {
	if s.tools == nil { // 装配漏了也不能把进程打挂
		writeJSON(w, http.StatusOK, toolchain.Response{Items: []toolchain.Tool{}, Available: false, Reason: "工具扫描未启用"})
		return
	}
	writeJSON(w, http.StatusOK, s.tools.Scan(r.Context()))
}

// newDoctorChecker 装配体检器：只把工具扫描的**缓存读口**交给它，
// doctor 因此不会产生子进程（契约 §10）。
func newDoctorChecker(cfg settings.Config, tools *toolchain.Scanner) *doctor.Checker {
	probes := doctor.Probes{
		// 提权规则：应该长什么样由 internal/actions 渲染，能不能用由 `sudo -n -l` 自证。
		// 这是 doctor 里唯一会跑子进程的一条（只读列举，参数固定）。
		SudoRule: sudoRuleProbe,
		SudoList: doctor.DefaultSudoList,
	}
	if tools != nil {
		probes.CachedTools = tools.Cached
	}
	return &doctor.Checker{Cfg: cfg, Probes: probes}
}

// sudoRuleProbe 把 actions 的渲染结果翻成 doctor 要核对的快照。
func sudoRuleProbe() (doctor.SudoRule, bool) {
	rule, err := actions.RenderSudoRule(actions.Env{})
	if err != nil {
		return doctor.SudoRule{}, false
	}
	return doctor.SudoRule{
		Path:     rule.Path,
		Content:  rule.Content,
		SHA256:   rule.SHA256,
		Commands: rule.Commands,
		Alias:    actions.SudoAlias,
	}, true
}

// logSudoRuleSummary 把「我们期望的 sha256」打进启动日志：事后 sudo sha256sum 一比，
// 就知道 /etc/sudoers.d/ai-stationd 有没有被人改过。能读到文件时顺带打实际值。
func logSudoRuleSummary() {
	rule, err := actions.RenderSudoRule(actions.Env{})
	if err != nil {
		log.Printf("提权规则：生成不出来（%v）", err)
		return
	}
	log.Printf("提权规则 %s（%s）期望 sha256=%s，允许 %d 条固定命令", rule.Path, rule.Mode, rule.SHA256, len(rule.Commands))
	b, readErr := os.ReadFile(rule.Path)
	if readErr != nil {
		log.Printf("提权规则：文件当前不可读（%v）——以工作站用户运行时它是 0440 root:root，属正常", readErr)
		return
	}
	actual := sha256.Sum256(b)
	if hex.EncodeToString(actual[:]) == rule.SHA256 {
		log.Printf("提权规则：文件实际 sha256 与期望一致")
		return
	}
	log.Printf("提权规则：文件实际 sha256=%x，与期望不一致（被改过，或二进制路径/主机名变了）", actual)
}

// handleDoctor 返回只读体检结果：只读文件 / /proc / PATH 与工具扫描缓存，
// 不执行任何命令，也不触发扫描（契约 §10）。
func (s *server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.doctor.Get())
}

// ---------- 受控执行面（契约 §11） ----------

// handleActions 返回动作目录。只读：不产生子进程，也不重新探测体检。
func (s *server) handleActions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.acts.Catalog())
}

// handleActionRun 执行一个动作。判定顺序：中间件先做 415（Content-Type）/403（跨站守卫），
// 进到 handler 之后是 404（查不到）→ 400（缺 confirm）→ 403（来源不是本机，在 actions.Run 里判）
// → 409（有动作在跑 / 现在不能执行）→ 200（执行事实）。
func (s *server) handleActionRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !actions.Known(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error":  "没有这个动作：" + actions.TruncateForMessage(id),
			"detail": "动作 id 只认契约 §11 表格里的七个常量，不接受任何其它取值。",
		})
		return
	}
	// 跨站三层守卫与 JSON 请求体校验已经在 sameOriginGuard 中间件里做完（契约 §12）。
	body, err := readLimited(r, 4<<10)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if json.Unmarshal(body, &req) != nil || !req.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":  "缺少 confirm: true",
			"detail": `改系统的动作要先在界面上二次确认；请求体只能是 {"confirm": true}。`,
		})
		return
	}
	// 动作不绑在请求 ctx 上：客户端断开（刷新、关标签）不许中断正在跑的 apt-get，
	// 装到一半被杀比慢更危险。预算由 actions 自己的总/单步超时负责。
	res, err := s.acts.Run(execute.Detached(r.Context()), id, sourceOf(r))
	if err != nil {
		var f *actions.Failure
		if errors.As(err, &f) {
			writeJSON(w, f.Status, map[string]string{"error": f.Message, "detail": f.Detail})
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// sourceOf 把「这次请求到底是不是本机」拼出来：回环地址 + 没有代理头才算本机。
//
// 判据只看「有没有这个头」，不看值：Header.Get 只取第一个值，于是
// 「首值为空 + 后续有值」和「纯空白值」都会穿过旧实现（实测能跑到 apt-get）。
// 这里用 Values() 判存在性，多值、空值、空白值一律算代理转发。
// 头名大小写不敏感（http.Header 已规范化）。
func sourceOf(r *http.Request) actions.Source {
	proxied := ""
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded", "X-Client-IP", "True-Client-IP"} {
		values := r.Header.Values(h)
		if len(values) == 0 {
			continue
		}
		proxied = h + " 存在（" + strconv.Itoa(len(values)) + " 个值）"
		break
	}
	return actions.Source{Addr: r.RemoteAddr, Proxied: proxied}
}

// requireJSONContentType 是跨站防护的第一层：只认 application/json。
func requireJSONContentType(r *http.Request) error {
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		return errors.New("缺少 Content-Type")
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "application/json" {
		return errors.New("Content-Type 必须是 application/json（收到 " + truncateHeader(ct) + "）")
	}
	return nil
}

// truncateHeader 把调用方能控制的头值截短再回显（不放大响应体）。
func truncateHeader(v string) string {
	v = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, v)
	if len(v) > 64 {
		return v[:64] + "…（已截断）"
	}
	if v == "" {
		return "空值"
	}
	return v
}

// ---------- 动作目录的体检来源（actions.Verifier） ----------

func snapshotOf(c doctor.Check) actions.CheckSnapshot {
	return actions.CheckSnapshot{
		ID: c.ID, Title: c.Title, Status: string(c.Status), Detail: c.Detail, Code: c.Code,
	}
}

// Snapshots 返回缓存的体检结论：目录接口不为它重新探测。
func (s *server) Snapshots() map[string]actions.CheckSnapshot {
	out := map[string]actions.CheckSnapshot{}
	if s.doctor == nil {
		return out
	}
	for _, c := range s.doctor.Get().Checks {
		out[c.ID] = snapshotOf(c)
	}
	return out
}

// CheckIDs 返回体检的全部 check id（启动断言：每个动作都要有一条体检依据）。
func (s *server) CheckIDs() []string {
	if s.doctor == nil {
		return nil
	}
	res := s.doctor.Get()
	ids := make([]string, 0, len(res.Checks))
	for _, c := range res.Checks {
		ids = append(ids, c.ID)
	}
	return ids
}

// Recheck 强制重探一条检查。cfg 非 nil 时按这份配置跑（刚写盘、daemon 还没重启），
// 用一次性 checker，不改动正在服务的体检器。
func (s *server) Recheck(id string, cfg *settings.Config) (actions.CheckSnapshot, bool) {
	var res doctor.Result
	if cfg != nil {
		res = newDoctorChecker(*cfg, s.tools).Run()
	} else if s.doctor != nil {
		res = s.doctor.Run()
	}
	for _, c := range res.Checks {
		if c.ID == id {
			return snapshotOf(c), true
		}
	}
	return actions.CheckSnapshot{}, false
}

func (s *server) handleWireguard(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.wg.Get())
}

func (s *server) handleSelftestGet(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.SelftestTimeoutDuration())
	defer cancel()
	writeJSON(w, http.StatusOK, s.selfTest.Get(ctx))
}

func (s *server) handleSelftestRun(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.SelftestTimeoutDuration())
	defer cancel()
	writeJSON(w, http.StatusOK, s.selfTest.Run(ctx))
}

func (s *server) handleLinksGet(w http.ResponseWriter, r *http.Request) {
	f, err := s.links.Get()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *server) handleLinksPut(w http.ResponseWriter, r *http.Request) {
	body, err := readLimited(r, 256<<10)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f, err := s.links.Put(body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// handleManifestGet 返回当前生效的服务清单；文件不存在时用自动发现兜底（source=discovered）。
func (s *server) handleManifestGet(w http.ResponseWriter, r *http.Request) {
	f, err := s.man.Read()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if f.Source == manifest.SourceDiscovered {
		// 复用 /api/services 的自动发现结果，让编辑器打开时就有东西可编。
		f.Services = discoveredManifest(s.svc.Get())
	}
	writeJSON(w, http.StatusOK, f)
}

// handleManifestPut 校验后原子写盘，并立刻生效（清缓存重读清单，不重启 daemon）。
func (s *server) handleManifestPut(w http.ResponseWriter, r *http.Request) {
	body, err := readLimited(r, 256<<10)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.man.Write(body)
	if err != nil {
		var ve *manifest.ValidationError
		if errors.As(err, &ve) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": ve.Message, "field": ve.Field})
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.svc.Invalidate()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "path": res.Path, "count": res.Count, "backup": res.Backup,
	})
}

// discoveredManifest 把自动发现结果转成清单条目（只填能从单元信息得出的字段）。
//
// 自动发现的 id 来自 systemd 单元名 / docker 容器名（可能大写、含 @、超长），
// desc 可能是整行英文说明。契约 §9 承诺 discovered 条目能直接编辑后保存，
// 所以这里先把 id / desc 规整成合法形态：小写、非法字符换 -、去重加后缀、
// desc 按 rune 截到 80。
func discoveredManifest(resp services.Response) []manifest.Service {
	out := []manifest.Service{}
	used := map[string]bool{}
	for _, it := range resp.Items {
		if it.Source != "discovered" {
			continue
		}
		// 端口只取前 MaxPorts 个：校验上限是 8，多出来的带回去必然 400。
		ports := it.Ports
		if len(ports) > manifest.MaxPorts {
			ports = ports[:manifest.MaxPorts]
		}
		out = append(out, manifest.Service{
			ID:    uniqueSlug(it.ID, used),
			Kind:  it.Kind,
			Unit:  truncateRunes(it.Unit, manifest.MaxUnitLen),
			Ports: manifest.PortsFromInts(ports),
			Desc:  truncateRunes(it.Desc, manifest.MaxDescLen),
		})
	}
	return out
}

// slugInvalid 是 id 字符集之外的所有字符（含 @ 空格 : / 等），连续一段换成一个 -。
var slugInvalid = regexp.MustCompile(`[^a-z0-9._-]+`)

// slugify 把单元名 / 容器名变成合法 id：小写 → 非法字符换 - → 去首尾标点 →
// 截到 64 字符（id 校验上限）。
func slugify(raw string) string {
	s := slugInvalid.ReplaceAllString(strings.ToLower(raw), "-")
	s = strings.Trim(s, "-._")
	if len(s) > 64 {
		s = s[:64]
	}
	if s == "" {
		s = "service"
	}
	return s
}

// uniqueSlug 给归一后重名的条目加 -2、-3…（后缀也算在 64 字符内）。
func uniqueSlug(raw string, used map[string]bool) string {
	base := slugify(raw)
	candidate := base
	for i := 2; used[candidate]; i++ {
		suffix := "-" + strconv.Itoa(i)
		trimmed := base
		if len(trimmed)+len(suffix) > 64 {
			trimmed = trimmed[:64-len(suffix)]
		}
		candidate = trimmed + suffix
	}
	used[candidate] = true
	return candidate
}

// truncateRunes 按 rune 截断，不切半个字。
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func readLimited(r *http.Request, max int64) ([]byte, error) {
	buf, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(buf)) > max {
		return nil, errors.New("请求体过大")
	}
	return buf, nil
}

// ---------- JSON 输出 ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		log.Printf("写响应失败: %v", err)
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
