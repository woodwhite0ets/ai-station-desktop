// ai-stationd — AI Station Desktop 的 Linux 轻量守护进程。
//
// 只做只读采集与白名单探活：不暴露任意 shell 执行。
// 接口契约见 docs/API-CONTRACT.md；配置见 docs/CONFIG.md，或跑 `ai-stationd --init` 生成模板。
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ai-station-desktop/daemon/internal/links"
	"ai-station-desktop/daemon/internal/selftest"
	"ai-station-desktop/daemon/internal/services"
	"ai-station-desktop/daemon/internal/settings"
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
		log.Printf("提示：未配置 servicesPath，/api/services 会返回空列表（模板见 config/services.example.json）")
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
	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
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
}

func newServer(cfg settings.Config) *server {
	sampler := sysinfo.NewSampler()
	sampler.Start()
	loader := &services.Loader{
		Path:         cfg.ServicesPath,
		Runner:       services.ExecRunner{},
		ProbeTimeout: 700 * time.Millisecond,
		CacheTTL:     3 * time.Second,
		Discover:     &services.Discoverer{},
	}
	return &server{
		cfg:      cfg,
		sampler:  sampler,
		svc:      loader,
		ops:      &services.Ops{Loader: loader},
		wg:       &wireguard.Reader{Iface: cfg.WGInterface, Dumper: wireguard.ExecDumper{}, Names: cfg.WGPeerNames},
		selfTest: &selftest.Runner{Bin: cfg.SelftestBin, Args: cfg.SelftestArgs, Timeout: cfg.SelftestTimeoutDuration()},
		links:    &links.Store{Path: cfg.LinksPath},
		tools:    &toolchain.Scanner{},
	}
}

// Close 释放后台采样。
func (s *server) Close() { s.sampler.Stop() }

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/services", s.handleServices)
	mux.HandleFunc("GET /api/tools", s.handleTools)
	mux.HandleFunc("GET /api/wireguard", s.handleWireguard)
	mux.HandleFunc("GET /api/selftest", s.handleSelftestGet)
	mux.HandleFunc("POST /api/selftest/run", s.handleSelftestRun)
	mux.HandleFunc("GET /api/services/{id}/logs", s.handleServiceLogs)
	mux.HandleFunc("POST /api/services/{id}/restart", s.handleServiceRestart)
	mux.HandleFunc("GET /api/links", s.handleLinksGet)
	mux.HandleFunc("PUT /api/links", s.handleLinksPut)
	return s.cors(s.auth(mux))
}

// ---------- 中间件 ----------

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
		got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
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
