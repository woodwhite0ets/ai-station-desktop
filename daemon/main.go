// ai-stationd — AI Station Desktop 的 Linux 轻量守护进程。
//
// 只做只读采集与白名单探活：不暴露任意 shell 执行。
// 接口契约见 docs/API-CONTRACT.md；本文件只负责配置、中间件与路由装配。
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"ai-station-desktop/daemon/internal/links"
	"ai-station-desktop/daemon/internal/selftest"
	"ai-station-desktop/daemon/internal/services"
	"ai-station-desktop/daemon/internal/sysinfo"
	"ai-station-desktop/daemon/internal/wireguard"
)

const version = "0.1.0"

func main() {
	addrFlag := flag.String("addr", "", "监听地址，默认 $AI_STATION_ADDR 或 127.0.0.1:7777")
	printVersion := flag.Bool("version", false, "输出版本号后退出")
	flag.Parse()

	if *printVersion {
		os.Stdout.WriteString("ai-stationd " + version + "\n")
		return
	}

	cfg := loadConfig()
	if *addrFlag != "" {
		cfg.Addr = *addrFlag
	}

	// 配置路径解析错了会安静地返回空列表，启动时就把结论打在日志里。
	for _, item := range []struct{ what, path string }{
		{"服务清单", cfg.ServicesPath},
		{"链接样例", cfg.LinksExample},
	} {
		if _, err := os.Stat(item.path); err != nil {
			log.Printf("⚠️ %s读不到：%s（建议在仓库根启动，或用环境变量指定绝对路径）", item.what, item.path)
		}
	}

	srv := newServer(cfg)
	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	log.Printf("ai-stationd %s 监听 %s（token=%s）", version, cfg.Addr, maskToken(cfg.Token))
	log.Printf("配置：服务清单=%s 链接=%s 样例=%s", cfg.ServicesPath, cfg.LinksPath, cfg.LinksExample)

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

// config 全部来自环境变量或命令行，源码里不留任何真实地址/凭据。
type config struct {
	Addr            string
	Token           string
	ServicesPath    string
	LinksPath       string
	LinksExample    string
	WGInterface     string
	WGPeerNames     map[string]string
	SelftestBin     string
	SelftestArgs    []string
	SelftestTimeout time.Duration
	DiskMounts      []string
	AllowedOrigins  []string
}

// resolveRepoPath 把相对的配置路径解析成真实文件：
// 先看当前工作目录，再从可执行文件所在目录向上最多 3 层找同名文件。
// 这样从 daemon/ 或仓库根启动都能读到 config/links.example.json，不会静默返回空分组。
func resolveRepoPath(rel string) string {
	if rel == "" || filepath.IsAbs(rel) {
		return rel
	}
	if _, err := os.Stat(rel); err == nil {
		return rel
	}
	exe, err := os.Executable()
	if err != nil {
		return rel
	}
	dir := filepath.Dir(exe)
	for i := 0; i < 4; i++ {
		candidate := filepath.Join(dir, rel)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return rel
}

func loadConfig() config {
	return config{
		Addr:            env("AI_STATION_ADDR", "127.0.0.1:7777"),
		Token:           os.Getenv("AI_STATION_TOKEN"),
		ServicesPath:    env("SERVICES_JSON_PATH", "/opt/ai-station/services.json"),
		LinksPath:       env("LINKS_JSON_PATH", "config/links.local.json"),
		LinksExample:    env("LINKS_EXAMPLE_PATH", "config/links.example.json"),
		WGInterface:     env("WG_INTERFACE", "wg0"),
		WGPeerNames:     wireguard.NamesFromEnv(os.Getenv("WG_PEER_NAMES")),
		SelftestBin:     env("SELFTEST_BIN", "selftest"),
		SelftestArgs:    strings.Fields(env("SELFTEST_ARGS", "--json")),
		SelftestTimeout: durEnv("SELFTEST_TIMEOUT", 180*time.Second),
		DiskMounts:      splitCSV(env("DISK_MOUNTS", "/,/data")),
		AllowedOrigins: splitCSV(env("AI_STATION_ALLOWED_ORIGINS",
			"http://localhost:4190,http://127.0.0.1:4190,tauri://localhost,http://tauri.localhost")),
	}
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func durEnv(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func splitCSV(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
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
	cfg      config
	sampler  *sysinfo.Sampler
	svc      *services.Loader
	wg       *wireguard.Reader
	selfTest *selftest.Runner
	links    *links.Store
}

func newServer(cfg config) *server {
	sampler := sysinfo.NewSampler()
	sampler.Start()
	st := &selftest.Runner{Bin: cfg.SelftestBin, Args: cfg.SelftestArgs, Timeout: cfg.SelftestTimeout}
	return &server{
		cfg:     cfg,
		sampler: sampler,
		svc: &services.Loader{
			Path:         cfg.ServicesPath,
			Runner:       services.ExecRunner{},
			ProbeTimeout: 700 * time.Millisecond,
			CacheTTL:     3 * time.Second,
		},
		wg:       &wireguard.Reader{Iface: cfg.WGInterface, Dumper: wireguard.ExecDumper{}, Names: cfg.WGPeerNames},
		selfTest: st,
		links:    &links.Store{Path: cfg.LinksPath, ExamplePath: cfg.LinksExample},
	}
}

// Close 释放后台采样。
func (s *server) Close() { s.sampler.Stop() }

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/services", s.handleServices)
	mux.HandleFunc("GET /api/wireguard", s.handleWireguard)
	mux.HandleFunc("GET /api/selftest", s.handleSelftestGet)
	mux.HandleFunc("POST /api/selftest/run", s.handleSelftestRun)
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
				writeErr(w, http.StatusForbidden, "未设置 AI_STATION_TOKEN，只允许本机回环访问")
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

// cors：只放行白名单 Origin（Vite dev / Tauri），预检直接 204。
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
		"version":   version,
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

func (s *server) handleWireguard(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.wg.Get())
}

func (s *server) handleSelftestGet(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.selfTestTimeout())
	defer cancel()
	writeJSON(w, http.StatusOK, s.selfTest.Get(ctx))
}

func (s *server) handleSelftestRun(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.selfTestTimeout())
	defer cancel()
	writeJSON(w, http.StatusOK, s.selfTest.Run(ctx))
}

func (s *server) selfTestTimeout() time.Duration {
	if s.cfg.SelftestTimeout > 0 {
		return s.cfg.SelftestTimeout
	}
	return 180 * time.Second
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
	lr := io.LimitReader(r.Body, max+1)
	buf, err := io.ReadAll(lr)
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
