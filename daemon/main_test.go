package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ai-station-desktop/daemon/internal/links"
	"ai-station-desktop/daemon/internal/selftest"
	"ai-station-desktop/daemon/internal/services"
	"ai-station-desktop/daemon/internal/settings"
	"ai-station-desktop/daemon/internal/wireguard"
)

const selftestJSON = `{"results":[{"name":"用例一","why":"理由","ok":true,"detail":"ok"}],"failed":0,"skipped":0,"at":"2026-12-05 22:37"}`

func testConfig(t *testing.T) settings.Config {
	t.Helper()
	dir := t.TempDir()
	svcPath := filepath.Join(dir, "services.json")
	if err := os.WriteFile(svcPath, []byte(`{"services":[{"id":"demo","kind":"cmd","unit":"","ports":[],"desc":"演示"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := settings.Defaults()
	cfg.ServicesPath = svcPath
	cfg.LinksPath = filepath.Join(dir, "links.json")
	cfg.SelftestBin = "selftest"
	cfg.SelftestTimeout = "5s"
	cfg.AllowedOrigins = []string{"http://localhost:4190"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// newTestServer 装配 handler，并把外部依赖替换成确定性替身。
func newTestServer(t *testing.T, cfg settings.Config) *server {
	t.Helper()
	s := newServer(cfg)
	t.Cleanup(s.Close)
	s.svc = &services.Loader{Path: cfg.ServicesPath, Runner: fakeUnitActive{}, CacheTTL: time.Minute}
	s.ops = &services.Ops{Loader: s.svc, Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return []byte("log line 1\nlog line 2\n"), nil
	}}
	s.wg = &wireguard.Reader{Iface: cfg.WGInterface, Dumper: fakeDumper{}}
	s.selfTest = &selftest.Runner{Bin: "selftest", Timeout: 5 * time.Second, Exec: func(ctx context.Context, bin string, args []string) ([]byte, error) {
		return []byte(selftestJSON), nil
	}}
	s.links = &links.Store{Path: cfg.LinksPath}
	return s
}

type fakeUnitActive struct{}

func (fakeUnitActive) UnitActive(kind, unit string) bool { return unit != "" }

type fakeDumper struct{}

func (fakeDumper) Dump(iface string) ([]byte, error) { return []byte(iface + "-dump"), nil }

func do(t *testing.T, h http.Handler, method, path, remote string, headers map[string]string, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	r.RemoteAddr = remote
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHealthNeedsNoAuthFromAnywhere(t *testing.T) {
	cfg := testConfig(t)
	cfg.Token = "secret-token"
	s := newTestServer(t, cfg)
	w := do(t, s.routes(), "GET", "/api/health", "198.51.100.7:1234", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d，期望 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type=%q", ct)
	}
	var got struct {
		OK        bool   `json:"ok"`
		Version   string `json:"version"`
		Hostname  string `json:"hostname"`
		UptimeSec uint64 `json:"uptimeSec"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v (%s)", err, w.Body.String())
	}
	if !got.OK || got.Version != buildVersion() || got.Hostname == "" {
		t.Fatalf("health 字段不符合契约: %+v", got)
	}
}

func TestTokenAuth(t *testing.T) {
	cfg := testConfig(t)
	cfg.Token = "s3cr3t"
	s := newTestServer(t, cfg)
	h := s.routes()

	if w := do(t, h, "GET", "/api/overview", "127.0.0.1:5000", nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("无 Token 应 401，实际 %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/overview", "127.0.0.1:5000", map[string]string{"Authorization": "Bearer wrong"}, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("错误 Token 应 401，实际 %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/overview", "127.0.0.1:5000", map[string]string{"Authorization": "Bearer s3cr3t"}, ""); w.Code != http.StatusOK {
		t.Fatalf("正确 Token 应 200，实际 %d: %s", w.Code, w.Body.String())
	}
}

func TestLoopbackOnlyWithoutToken(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	if w := do(t, h, "GET", "/api/overview", "198.51.100.7:1234", nil, ""); w.Code != http.StatusForbidden {
		t.Fatalf("非回环未鉴权应 403，实际 %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/overview", "127.0.0.1:1234", nil, ""); w.Code != http.StatusOK {
		t.Fatalf("回环应放行，实际 %d: %s", w.Code, w.Body.String())
	}
	if w := do(t, h, "GET", "/api/overview", "[::1]:1234", nil, ""); w.Code != http.StatusOK {
		t.Fatalf("IPv6 回环应放行，实际 %d", w.Code)
	}
}

func TestOverviewContractShape(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	w := do(t, s.routes(), "GET", "/api/overview", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	var got struct {
		Hostname  string `json:"hostname"`
		UptimeSec uint64 `json:"uptimeSec"`
		CPU       struct {
			Model    string  `json:"model"`
			Cores    int     `json:"cores"`
			Load1    float64 `json:"load1"`
			UsagePct float64 `json:"usagePct"`
		} `json:"cpu"`
		Memory struct {
			TotalBytes uint64  `json:"totalBytes"`
			UsedBytes  uint64  `json:"usedBytes"`
			UsedPct    float64 `json:"usedPct"`
		} `json:"memory"`
		Disks []struct {
			Mount      string  `json:"mount"`
			TotalBytes uint64  `json:"totalBytes"`
			UsedBytes  uint64  `json:"usedBytes"`
			UsedPct    float64 `json:"usedPct"`
		} `json:"disks"`
		Summary map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不可按契约解析: %v (%s)", err, w.Body.String())
	}
	if got.Hostname == "" || got.CPU.Model == "" || got.Memory.TotalBytes == 0 {
		t.Fatalf("关键字段缺失: %+v", got)
	}
	if len(got.Disks) != 1 || got.Disks[0].Mount != "/" {
		t.Fatalf("disks 异常: %+v", got.Disks)
	}
	for _, k := range []string{"servicesTotal", "servicesHealthy", "selftestPassed", "selftestTotal"} {
		if _, ok := got.Summary[k]; !ok {
			t.Fatalf("summary 缺字段 %q: %+v", k, got.Summary)
		}
	}
	if got.Summary["servicesTotal"] != 1 || got.Summary["selftestTotal"] != 0 {
		t.Fatalf("summary 计数不符（selftest 未跑时不应触发执行）: %+v", got.Summary)
	}
}

func TestSelftestEndpoints(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	w := do(t, h, "GET", "/api/selftest", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	var res struct {
		RanAt   string `json:"ranAt"`
		Passed  int    `json:"passed"`
		Failed  int    `json:"failed"`
		Skipped int    `json:"skipped"`
		Cases   []struct {
			Name   string `json:"name"`
			OK     bool   `json:"ok"`
			Detail string `json:"detail"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if res.Passed != 1 || len(res.Cases) != 1 {
		t.Fatalf("取值错误: %+v", res)
	}
	if w := do(t, h, "POST", "/api/selftest/run", "127.0.0.1:1", nil, ""); w.Code != http.StatusOK {
		t.Fatalf("POST run status=%d", w.Code)
	}
	// overview 现在应带上 selftest 计数。
	ov := do(t, h, "GET", "/api/overview", "127.0.0.1:1", nil, "")
	if !strings.Contains(ov.Body.String(), `"selftestTotal":1`) {
		t.Fatalf("overview 未反映缓存结果: %s", ov.Body.String())
	}
}

func TestServiceLogsEndpoint(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	// 清单里的 demo（kind=cmd）也能读日志（走 journalctl 分支，由替身返回内容）
	w := do(t, h, "GET", "/api/services/demo/logs?lines=10", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var res struct {
		ID        string   `json:"id"`
		Lines     []string `json:"lines"`
		Available bool     `json:"available"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.ID != "demo" || len(res.Lines) != 2 || !res.Available {
		t.Fatalf("日志响应不符合契约: %+v", res)
	}

	// 清单外 id：404，且不执行任何命令
	if w := do(t, h, "GET", "/api/services/not-in-inventory/logs", "127.0.0.1:1", nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("清单外 id 应 404，实际 %d", w.Code)
	}
}

func TestServiceRestartEndpoint(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	// kind=cmd 的条目禁止重启（403），不会真的执行
	if w := do(t, h, "POST", "/api/services/demo/restart", "127.0.0.1:1", nil, ""); w.Code != http.StatusForbidden {
		t.Fatalf("cmd 条目应 403，实际 %d %s", w.Code, w.Body.String())
	}
	// 清单外 404
	if w := do(t, h, "POST", "/api/services/ghost/restart", "127.0.0.1:1", nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("清单外应 404，实际 %d", w.Code)
	}
}

func TestServiceRestartAllowed(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "svc.json")
	if err := os.WriteFile(path, []byte(`{"services":[{"id":"app","kind":"system","unit":"app.service","ports":[]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.ServicesPath = path
	s := newTestServer(t, cfg)
	h := s.routes()

	w := do(t, h, "POST", "/api/services/app/restart", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var res struct {
		OK bool   `json:"ok"`
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.ID != "app" {
		t.Fatalf("重启响应不符合契约: %+v", res)
	}
}

type failingDumper struct{}

func (failingDumper) Dump(iface string) ([]byte, error) {
	return nil, errors.New(`exec: "wg": executable file not found in $PATH`)
}

func TestToolsEndpoint(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	w := do(t, h, "GET", "/api/tools", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var res struct {
		Items []struct {
			ID        string `json:"id"`
			Installed bool   `json:"installed"`
			Hint      string `json:"hint"`
		} `json:"items"`
		Available bool `json:"available"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("响应不可解析: %v (%s)", err, w.Body.String())
	}
	if !res.Available {
		t.Fatal("工具扫描应可用")
	}
	if len(res.Items) < 15 {
		t.Fatalf("白名单条目太少: %d", len(res.Items))
	}
	// 至少 git 装了（测试机必然有），且未安装的条目要带提示
	var git, hinted bool
	for _, it := range res.Items {
		if it.ID == "git" && it.Installed {
			git = true
		}
		if !it.Installed && it.Hint != "" {
			hinted = true
		}
	}
	if !git {
		t.Fatal("git 应被识别为已安装")
	}
	if !hinted {
		t.Fatal("未安装的工具应带安装提示")
	}
}

func TestWireguardDegrades(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	s.wg = &wireguard.Reader{Iface: cfg.WGInterface, Dumper: failingDumper{}}
	w := do(t, s.routes(), "GET", "/api/wireguard", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"interface":"wg0"`) || !strings.Contains(body, `"peers":[]`) {
		t.Fatalf("降级响应不符合契约: %s", body)
	}
	// 契约 §7：可选模块降级必须带 available/reason
	if !strings.Contains(body, `"available":false`) || !strings.Contains(body, `"reason":`) {
		t.Fatalf("降级缺 available/reason: %s", body)
	}
}

func TestLinksHTTPRoundTrip(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	// 用户配置不存在时返回空分组：不塞假域名，由界面引导创建。
	w := do(t, h, "GET", "/api/links", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"groups":[]`) {
		t.Fatalf("GET 空配置异常: %d %s", w.Code, w.Body.String())
	}

	body := `{"groups":[{"id":"workstation","title":"工作站核心","items":[{"id":"orca","name":"Orca","url":"https://orca.example.com","icon":"terminal","desc":"编排","shortcut":"Ctrl+1"}]}]}`
	w = do(t, h, "PUT", "/api/links", "127.0.0.1:1", map[string]string{"Content-Type": "application/json"}, body)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT 失败: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(cfg.LinksPath); err != nil {
		t.Fatalf("未落盘: %v", err)
	}
	w = do(t, h, "GET", "/api/links", "127.0.0.1:1", nil, "")
	if !strings.Contains(w.Body.String(), `"orca"`) {
		t.Fatalf("回读失败: %s", w.Body.String())
	}

	bad := `{"groups":[{"id":"g","title":"t","items":[{"id":"a","name":"A","url":"file:///etc/passwd"}]}]}`
	if w := do(t, h, "PUT", "/api/links", "127.0.0.1:1", nil, bad); w.Code != http.StatusBadRequest {
		t.Fatalf("非法 url 应 400，实际 %d", w.Code)
	}
}

func TestCORSAllowlist(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	// 配置里显式列出的 Origin 才放行
	w := do(t, h, "OPTIONS", "/api/overview", "127.0.0.1:1", map[string]string{"Origin": "http://localhost:4190"}, "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("预检 status=%d", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:4190" {
		t.Fatalf("ACAO=%q", got)
	}

	w = do(t, h, "GET", "/api/health", "127.0.0.1:1", map[string]string{"Origin": "https://evil.example.com"}, "")
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("非白名单 Origin 不应放行，ACAO=%q", got)
	}
}

func TestUnknownRouteIs404(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	if w := do(t, s.routes(), "GET", "/api/nope", "127.0.0.1:1", nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("未知路由应 404，实际 %d", w.Code)
	}
	// 方法不匹配也不应 200。
	if w := do(t, s.routes(), "DELETE", "/api/links", "127.0.0.1:1", nil, ""); w.Code == http.StatusOK {
		t.Fatalf("DELETE /api/links 不应成功")
	}
}

func TestIsLoopback(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:1234":    true,
		"[::1]:1234":        true,
		"198.51.100.9:1234": false,
		"garbage":           false,
		"":                  false,
	}
	for in, want := range cases {
		if got := isLoopback(in); got != want {
			t.Fatalf("isLoopback(%q)=%v，期望 %v", in, got, want)
		}
	}
}
