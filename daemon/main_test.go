package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ai-station-desktop/daemon/internal/actions"
	"ai-station-desktop/daemon/internal/doctor"
	"ai-station-desktop/daemon/internal/links"
	"ai-station-desktop/daemon/internal/manifest"
	"ai-station-desktop/daemon/internal/selftest"
	"ai-station-desktop/daemon/internal/services"
	"ai-station-desktop/daemon/internal/settings"
	"ai-station-desktop/daemon/internal/stack"
	"ai-station-desktop/daemon/internal/toolchain"
	"ai-station-desktop/daemon/internal/wireguard"
)

// jsonCT 是「带 body 的改状态请求」必须带的内容类型（契约 §12）。
var jsonCT = map[string]string{"Content-Type": "application/json"}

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
	s.man = &manifest.Store{Path: cfg.ManifestPath()}
	// 体检端点的外部依赖也换成替身：不在单测里真扫 /proc 与 PATH。
	s.doctor = &doctor.Checker{Cfg: cfg, Probes: doctor.Probes{
		GOOS:   "linux",
		GOARCH: "amd64",
		ReadFile: func(p string) ([]byte, error) {
			if p == "/etc/os-release" {
				return []byte("PRETTY_NAME=\"Ubuntu 24.04 LTS\"\nID=ubuntu\nID_LIKE=debian\n"), nil
			}
			return nil, os.ErrNotExist
		},
		Stat:     func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Geteuid:  func() int { return 1000 },
		Getenv:   func(string) string { return "tester" },
		Username: func() (string, error) { return "tester", nil },
		CachedTools: func() (toolchain.Response, bool) {
			return toolchain.Response{Available: true, Items: []toolchain.Tool{
				{ID: "claude", Category: toolchain.CatAgent, Installed: true},
			}}, true
		},
		Now: func() time.Time { return time.Date(2026, 12, 6, 21, 4, 11, 0, time.FixedZone("CST", 8*3600)) },
	}}
	// 受控执行面（契约 §11）的外部依赖也换成替身：绝不在单测里真装东西、真写系统目录。
	actionsDir := t.TempDir()
	s.acts.Runner = func(context.Context, []string) (int, []byte, error) {
		return 0, []byte("替身：没有真执行"), nil
	}
	s.acts.LogPath = filepath.Join(actionsDir, "actions.log")
	s.acts.Env = actions.Env{
		// 默认替身：sudo/apt-get/systemctl 在 PATH 里（真实工作站通常如此），
		// curl/node/git 没装；/run/systemd/system 存在，单元文件不存在。
		LookPath: func(bin string) (string, error) {
			switch bin {
			case "sudo", "apt-get", systemctlName:
				return "/usr/bin/" + bin, nil
			}
			return "", exec.ErrNotFound
		},
		ReadFile: func(p string) ([]byte, error) {
			if p == "/etc/os-release" {
				return []byte("PRETTY_NAME=\"Ubuntu 24.04 LTS\"\nID=ubuntu\nID_LIKE=debian\n"), nil
			}
			return nil, os.ErrNotExist
		},
		// 系统路径按「root 所有的 0755」替身：规则与所有权校验都要求它们可信。
		Stat:         func(p string) (os.FileInfo, error) { return trustedRootStat(p) },
		Lstat:        func(p string) (os.FileInfo, error) { return trustedRootStat(p) },
		EvalSymlinks: func(p string) (string, error) { return p, nil },
		Geteuid:      func() int { return 1000 },
		Getenv:       func(string) string { return "" },
		LookupUser: func() (string, string, string, string, error) {
			return "tester", "1000", "/home/tester", "tester", nil
		},
		Executable: func() (string, error) { return "/opt/ai-stationd/ai-stationd", nil },
		Rand:       bytes.NewReader(bytes.Repeat([]byte{0x2a}, 64)),
		Now:        func() time.Time { return time.Date(2026, 12, 6, 21, 4, 11, 0, time.UTC) },
		UnitPath:   filepath.Join(actionsDir, "ai-stationd.service"),
	}
	// 装配测试（契约 §11 红线 5）：用真实的 doctor 检查集跑一遍启动断言。
	// 这里就是生产路径——有人把 doctor 的 check id 改错，这一行会让 CI 红，
	// 而不是等 daemon 在用户机器上 crash-loop 才发现。
	if err := s.acts.SelfCheck(); err != nil {
		t.Fatalf("动作目录与真实体检装配不上：%v", err)
	}
	return s
}

// dockerPorts 生成 n 条 docker ps 的端口映射文本（n 个宿主端口）。
func dockerPorts(n int) string {
	parts := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		parts = append(parts, fmt.Sprintf("0.0.0.0:%d->%d/tcp", 9000+i, i))
	}
	return strings.Join(parts, ", ")
}

// systemctlName 是 PATH 里必须能找到的 systemctl（hasSystemd 的前提之一）。
const systemctlName = "systemctl"

// trustedRootStat 是「root 所有的系统路径」替身：目录链与 /usr/bin/* 都可信。
func trustedRootStat(p string) (os.FileInfo, error) {
	switch p {
	case "/", "/usr", "/usr/local", "/usr/local/bin", "/usr/bin", "/opt", "/run/systemd/system":
		return fakeDirInfo{}, nil
	}
	return fakeRootFile{}, nil
}

type fakeRootFile struct{}

func (fakeRootFile) Name() string       { return "bin" }
func (fakeRootFile) Size() int64        { return 4096 }
func (fakeRootFile) Mode() os.FileMode  { return 0o755 }
func (fakeRootFile) ModTime() time.Time { return time.Time{} }
func (fakeRootFile) IsDir() bool        { return false }
func (fakeRootFile) Sys() any           { return &syscall.Stat_t{Uid: 0} }

// fakeDirInfo 让 /run/systemd/system 看起来存在（hasSystemd 的前提）。
type fakeDirInfo struct{}

func (fakeDirInfo) Name() string       { return "system" }
func (fakeDirInfo) Size() int64        { return 0 }
func (fakeDirInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (fakeDirInfo) ModTime() time.Time { return time.Time{} }
func (fakeDirInfo) IsDir() bool        { return true }
func (fakeDirInfo) Sys() any           { return &syscall.Stat_t{Uid: 0} }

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
	// 刻意**不**替调用方补任何头：上一版助手默认补 Content-Type，
	// 正好把「无 body 的 POST 被 415」这类回归盖住了（第四轮误伤就是这么漏掉的）。
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			r.Host = v // Host 不是普通头，同源判断要用它
			continue
		}
		if v == "" {
			r.Header.Del(k)
			continue
		}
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

	// 401 分两句：没带 Bearer 告诉怎么带，带了不匹配只说无效。
	w := do(t, h, "GET", "/api/overview", "127.0.0.1:5000", nil, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("无 Token 应 401，实际 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "需要 Bearer Token") || strings.Contains(w.Body.String(), "Bearer Token 无效") {
		t.Fatalf("没带 Bearer 应提示怎么带（而不是「无效」），实际 %s", w.Body.String())
	}
	w = do(t, h, "GET", "/api/overview", "127.0.0.1:5000", map[string]string{"Authorization": "Bearer wrong"}, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("错误 Token 应 401，实际 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "Bearer Token 无效") {
		t.Fatalf("带了但不匹配应报「Bearer Token 无效」，实际 %s", w.Body.String())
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
	if w := do(t, h, "PUT", "/api/links", "127.0.0.1:1", jsonCT, bad); w.Code != http.StatusBadRequest {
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

func TestManifestHTTPRoundTrip(t *testing.T) {
	cfg := testConfig(t)
	// 清单条目：只有 id/kind/unit/ports/desc/probe 六个字段。
	legacy := `{"services":[
		{"id":"caddy","kind":"system","unit":"caddy","ports":[{"port":443,"bind":"public"},80],"desc":"反代"},
		{"id":"kb","kind":"user","unit":"kb","ports":[],"desc":"知识库"}
	]}`
	if err := os.WriteFile(cfg.ServicesPath, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, cfg)
	h := s.routes()

	w := do(t, h, "GET", "/api/manifest", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET 失败: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Source   string           `json:"source"`
		Path     string           `json:"path"`
		ReadOnly bool             `json:"readOnly"`
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if got.Source != "file" || got.Path != cfg.ServicesPath || got.ReadOnly {
		t.Fatalf("source/path/readOnly 异常: %+v", got)
	}
	if len(got.Services) != 2 {
		t.Fatalf("条目数=%d: %s", len(got.Services), w.Body.String())
	}
	// 六个字段，不多不少：不能再有 name / port / group / note。
	allowed := map[string]bool{"id": true, "kind": true, "unit": true, "ports": true, "desc": true, "probe": true}
	for _, svc := range got.Services {
		for k := range svc {
			if !allowed[k] {
				t.Fatalf("GET manifest 多出了字段 %q: %s", k, w.Body.String())
			}
		}
		if svc["probe"] != nil {
			t.Fatalf("没有声明的条目不该出现 probe: %v", svc)
		}
		if svc["desc"] != "反代" && svc["id"] == "caddy" {
			t.Fatalf("desc 未原样返回: %v", svc)
		}
	}

	// 前端把 GET 结果原样保存：bind 必须还在，形状不能变。
	putBody, err := json.Marshal(map[string]any{"services": got.Services})
	if err != nil {
		t.Fatal(err)
	}
	w = do(t, h, "PUT", "/api/manifest", "127.0.0.1:1", map[string]string{"Content-Type": "application/json"}, string(putBody))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT 失败: %d %s", w.Code, w.Body.String())
	}
	var put struct {
		OK     bool   `json:"ok"`
		Path   string `json:"path"`
		Count  int    `json:"count"`
		Backup string `json:"backup"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &put); err != nil {
		t.Fatal(err)
	}
	if !put.OK || put.Count != 2 || put.Path != cfg.ServicesPath || put.Backup != cfg.ServicesPath+".bak" {
		t.Fatalf("PUT 回执异常: %s", w.Body.String())
	}
	if _, err := os.Stat(put.Backup); err != nil {
		t.Fatalf("旧清单未备份: %v", err)
	}
	saved, err := os.ReadFile(cfg.ServicesPath)
	if err != nil {
		t.Fatal(err)
	}
	var savedFile struct {
		Services []map[string]json.RawMessage `json:"services"`
	}
	if err := json.Unmarshal(saved, &savedFile); err != nil {
		t.Fatalf("写出的清单不是合法 JSON: %v", err)
	}
	for _, svc := range savedFile.Services {
		for k := range svc {
			if !allowed[k] {
				t.Fatalf("写出的条目多出了字段 %q（只允许 id/kind/unit/ports/desc/probe）:\n%s", k, saved)
			}
		}
	}
	if !strings.Contains(string(saved), `"bind": "public"`) {
		t.Fatalf("保存后 ports[].bind 被抹掉:\n%s", saved)
	}

	// 再 GET 一次：与保存前语义一致（界面保存一次不丢信息）。
	w = do(t, h, "GET", "/api/manifest", "127.0.0.1:1", nil, "")
	var again struct {
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(got.Services)
	after, _ := json.Marshal(again.Services)
	if string(before) != string(after) {
		t.Fatalf("读入→保存→再读，清单变了:\nbefore=%s\nafter=%s", before, after)
	}

	// 写入后立即生效：不用重启，/api/services 应立刻是新条目。
	w = do(t, h, "GET", "/api/services", "127.0.0.1:1", nil, "")
	if !strings.Contains(w.Body.String(), `"id":"kb"`) || strings.Contains(w.Body.String(), `"id":"demo"`) {
		t.Fatalf("清单写入后没有立即生效: %s", w.Body.String())
	}

	// 校验失败要带 JSONPath 风格的 field 和一句人话。
	bad := `{"services":[{"id":"orca","kind":"system","unit":"a"},{"id":"orca","kind":"system","unit":"b"}]}`
	w = do(t, h, "PUT", "/api/manifest", "127.0.0.1:1", jsonCT, bad)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("重复 id 应 400，实际 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"field":"services[1].id"`) || !strings.Contains(w.Body.String(), "重复") {
		t.Fatalf("400 响应缺 field/人话: %s", w.Body.String())
	}

	// bind 其它值必须拒绝（前端下拉框之外的输入不许落盘）。
	badBind := `{"services":[{"id":"x","kind":"system","unit":"x","ports":[{"port":443,"bind":"wan"}]}]}`
	w = do(t, h, "PUT", "/api/manifest", "127.0.0.1:1", jsonCT, badBind)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"field":"services[0].ports[0].bind"`) {
		t.Fatalf("非法 bind 应 400: %d %s", w.Code, w.Body.String())
	}

	// 硬边界：cmd 探针必须被拒，且不能退化成执行。
	forbidden := `{"services":[{"id":"x","kind":"system","unit":"x","ports":[],"probe":{"type":"cmd"}}]}`
	w = do(t, h, "PUT", "/api/manifest", "127.0.0.1:1", jsonCT, forbidden)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"field":"services[0].probe.type"`) {
		t.Fatalf("cmd 探针应 400: %d %s", w.Code, w.Body.String())
	}
}

func TestManifestGETDiscoversWhenNoFile(t *testing.T) {
	cfg := testConfig(t)
	cfg.ServicesPath = filepath.Join(t.TempDir(), "missing.json")
	s := newTestServer(t, cfg)
	h := s.routes()

	w := do(t, h, "GET", "/api/manifest", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET 失败: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Source   string `json:"source"`
		Path     string `json:"path"`
		Services []any  `json:"services"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Source != "discovered" || got.Path != cfg.ServicesPath {
		t.Fatalf("没有清单文件时应回落自动发现: %s", w.Body.String())
	}
	if got.Services == nil {
		t.Fatalf("services 必须是数组而不是 null: %s", w.Body.String())
	}
}

// 自动发现的 id/desc 是脏的（大写、@、超长、重名），但契约承诺 discovered
// 条目能直接编辑后保存：GET 出来的每一条都必须能过 Validate，原样 PUT 回 200。
func TestManifestDiscoveredIsEditable(t *testing.T) {
	cfg := testConfig(t)
	cfg.ServicesPath = filepath.Join(t.TempDir(), "missing.json") // 没有清单文件 → discovered
	s := newTestServer(t, cfg)
	s.svc.Discover = &services.Discoverer{Exec: func(_ context.Context, name string, args ...string) ([]byte, error) {
		userCall := false
		for _, a := range args {
			if a == "--user" {
				userCall = true
			}
		}
		switch {
		case name == "systemctl" && userCall:
			return nil, errors.New("no user bus")
		case name == "systemctl":
			return []byte(strings.Join([]string{
				"NetworkManager.service loaded active running NetworkManager",
				"Dirmngr@etc-pacman.d-gnupg.service loaded active running dirmngr",
				"app-dev.lizardbyte.app.Sunshine.service loaded active running Sunshine",
				"foo@x.service loaded active running " + strings.Repeat("长描述", 60),
				"foo-x.service loaded active running 同一个 slug",
			}, "\n")), nil
		case name == "docker":
			return []byte("Web.Front\tnginx:latest\t0.0.0.0:8080->80/tcp\n" +
				"Many.Ports\timg:latest\t" + dockerPorts(10) + "\n"), nil
		}
		return nil, errors.New("unexpected command")
	}}
	h := s.routes()

	w := do(t, h, "GET", "/api/manifest", "127.0.0.1:1", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET 失败: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Source   string            `json:"source"`
		Services []json.RawMessage `json:"services"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Source != "discovered" || len(got.Services) == 0 {
		t.Fatalf("应回落自动发现: %s", w.Body.String())
	}

	ids := map[string]bool{}
	byID := map[string]manifest.Service{}
	for _, raw := range got.Services {
		var svc manifest.Service
		if err := json.Unmarshal(raw, &svc); err != nil {
			t.Fatalf("条目不是合法 JSON: %v", err)
		}
		// 单条校验通过 = 前端只改这一条也能保存。
		if err := manifest.Validate([]manifest.Service{svc}); err != nil {
			t.Fatalf("自动发现条目过不了自己的校验: %v（%s）", err, raw)
		}
		if len([]rune(svc.Desc)) > manifest.MaxDescLen {
			t.Fatalf("desc 未按 rune 截断: %d rune", len([]rune(svc.Desc)))
		}
		if ids[svc.ID] {
			t.Fatalf("id 重复: %s", svc.ID)
		}
		ids[svc.ID] = true
		byID[svc.ID] = svc
	}
	for _, want := range []string{"networkmanager", "dirmngr-etc-pacman.d-gnupg", "app-dev.lizardbyte.app.sunshine", "foo-x", "foo-x-2", "web.front", "many.ports"} {
		if !ids[want] {
			t.Fatalf("缺少归一后的 id %q，实际: %v", want, ids)
		}
	}
	// 10 个端口的容器：清单里只带前 8 个（校验上限），否则原样回灌必 400。
	if got := len(byID["many.ports"].Ports); got != manifest.MaxPorts {
		t.Fatalf("10 端口的容器应截到 %d 个，实际 %d", manifest.MaxPorts, got)
	}

	// 原样回灌：编辑器打开后直接点保存，必须 200。
	body, err := json.Marshal(map[string]any{"services": got.Services})
	if err != nil {
		t.Fatal(err)
	}
	w = do(t, h, "PUT", "/api/manifest", "127.0.0.1:1", map[string]string{"Content-Type": "application/json"}, string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("discovered 条目回灌应 200，实际 %d %s", w.Code, w.Body.String())
	}

	// 落盘后就是普通清单了。
	w = do(t, h, "GET", "/api/manifest", "127.0.0.1:1", nil, "")
	if !strings.Contains(w.Body.String(), `"source":"file"`) {
		t.Fatalf("保存后 source 应为 file: %s", w.Body.String())
	}
}

// TestDoctorEndpoint 守住契约 §10 的响应形状：14 条固定检查、三组、缓存。
func TestDoctorEndpoint(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	type doctorResp struct {
		GeneratedAt string `json:"generatedAt"`
		Platform    struct {
			OS   string `json:"os"`
			Arch string `json:"arch"`
			User string `json:"user"`
		} `json:"platform"`
		Summary struct {
			OK    int  `json:"ok"`
			Warn  int  `json:"warn"`
			Fail  int  `json:"fail"`
			Skip  int  `json:"skip"`
			Ready bool `json:"ready"`
		} `json:"summary"`
		Checks []struct {
			ID     string `json:"id"`
			Group  string `json:"group"`
			Title  string `json:"title"`
			Status string `json:"status"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}

	get := func() doctorResp {
		w := do(t, h, "GET", "/api/doctor", "127.0.0.1:5555", nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d，期望 200（%s）", w.Code, w.Body.String())
		}
		var got doctorResp
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("响应不是合法 JSON: %v", err)
		}
		return got
	}

	first := get()
	if len(first.Checks) != 15 {
		t.Fatalf("检查项=%d，期望 15", len(first.Checks))
	}
	if first.Platform.OS != "linux" || first.Platform.User != "tester" {
		t.Fatalf("platform=%+v", first.Platform)
	}
	sum := first.Summary.OK + first.Summary.Warn + first.Summary.Fail + first.Summary.Skip
	if sum != 15 {
		t.Fatalf("计数和=%d", sum)
	}
	if first.Summary.Ready {
		t.Fatalf("替身里既没有 curl 也没有自检命令，不该 ready")
	}
	for _, c := range first.Checks {
		if c.ID == "" || c.Group == "" || c.Title == "" || c.Status == "" || c.Detail == "" {
			t.Fatalf("检查项字段不全：%+v", c)
		}
	}

	// 缓存 10 秒：第二次请求不再走探测（计数探针，不靠 generatedAt）。
	if got := s.doctor.ProbeCount(); got != 1 {
		t.Fatalf("首次请求后探测次数=%d，期望 1", got)
	}
	second := get()
	if got := s.doctor.ProbeCount(); got != 1 {
		t.Fatalf("缓存期内第二次请求又探了一次：%d", got)
	}
	if first.GeneratedAt != second.GeneratedAt {
		t.Fatalf("缓存命中应返回同一份结果：%q vs %q", first.GeneratedAt, second.GeneratedAt)
	}
}

// TestDoctorNeverScansTools 守住「doctor 不产生子进程」：缓存为空时 agent-cli 只能 skip，
// 且注入的 runner 一次都不该被调用（/api/tools 那条路径才跑 --version）。
func TestDoctorNeverScansTools(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)

	// 扫描本身是并发的（每个工具一个 goroutine），计数必须原子，否则 -race 会红。
	var execCalls atomic.Int64
	scanner := &toolchain.Scanner{
		LookPath: func(string) (string, error) { return "/usr/local/bin/tool", nil },
		Exec: func(context.Context, string, ...string) ([]byte, error) {
			execCalls.Add(1)
			return []byte("9.9.9"), nil
		},
	}
	// 与 newServer 同一套装配（生产的接线方式），不是手工拼一个替身。
	s.doctor = newDoctorChecker(cfg, scanner)
	h := s.routes()

	body := func() map[string]any {
		w := do(t, h, "GET", "/api/doctor", "127.0.0.1:5555", nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d", w.Code)
		}
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("响应不是合法 JSON: %v", err)
		}
		return got
	}

	got := body()
	if execCalls.Load() != 0 {
		t.Fatalf("缓存为空时 doctor 触发了 %d 次子进程调用，期望 0", execCalls.Load())
	}
	found := false
	for _, raw := range got["checks"].([]any) {
		c := raw.(map[string]any)
		if c["id"] != "agent-cli" {
			continue
		}
		found = true
		if c["status"] != "skip" {
			t.Fatalf("缓存为空时 agent-cli 应为 skip，实际 %v（%v）", c["status"], c["detail"])
		}
		if d, _ := c["detail"].(string); !strings.Contains(d, "还没有工具扫描结果") {
			t.Fatalf("detail=%q，应说明缓存为空", d)
		}
	}
	if !found {
		t.Fatalf("响应里没有 agent-cli")
	}

	// 对照组：/api/tools 会真跑一轮（证明计数探针有效），之后 doctor 复用缓存
	s.tools = scanner
	if resp := s.tools.Scan(context.Background()); !resp.Available || execCalls.Load() == 0 {
		t.Fatalf("/api/tools 扫描应触发子进程：execCalls=%d", execCalls.Load())
	}
	before := execCalls.Load()
	_ = body()
	if execCalls.Load() != before {
		t.Fatalf("doctor 在缓存已有时又跑了 %d 次子进程", execCalls.Load()-before)
	}
}

// ---------- 受控执行面：契约 §11 ----------

func TestActionsEndpoint(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	// 发行版认得出来，这样 install.* 的判定才会走到「进程没有权限」这一层。
	s.acts.Env.ReadFile = func(p string) ([]byte, error) {
		if p == "/etc/os-release" {
			return []byte("ID=ubuntu\nID_LIKE=debian\n"), nil
		}
		return nil, os.ErrNotExist
	}
	h := s.routes()

	w := do(t, h, "GET", "/api/actions", "127.0.0.1:5555", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d（%s）", w.Code, w.Body.String())
	}
	var got struct {
		Running *struct {
			ID        string `json:"id"`
			StartedAt string `json:"startedAt"`
		} `json:"running"`
		Actions []struct {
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
			Privilege       *struct {
				Mode   string `json:"mode"`
				Detail string `json:"detail"`
			} `json:"privilege"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if got.Running != nil {
		t.Fatalf("空闲时 running 必须是 null：%+v", got.Running)
	}
	wantIDs := []string{"install.curl", "install.node", "install.git",
		"set.token", "set.listen-loopback", "enable.autostart", "enable.privileged"}
	if len(got.Actions) != len(wantIDs) {
		t.Fatalf("动作数=%d，期望 %d", len(got.Actions), len(wantIDs))
	}
	for i, id := range wantIDs {
		a := got.Actions[i]
		if a.ID != id {
			t.Fatalf("第 %d 项 id=%s，期望 %s", i, a.ID, id)
		}
		if a.Title == "" || a.Summary == "" || a.VerifyCheckID == "" || a.DependsOn == nil {
			t.Fatalf("%s 字段不全：%+v", id, a)
		}
		if a.Available == (a.BlockedReason != "") {
			t.Fatalf("%s 的 available 与 blockedReason 不自洽：%+v", id, a)
		}
	}

	// 替身里 curl 没装（体检 warn），进程不是 root 且没有提权规则：
	// 需要 root 的动作必须挡住，并指向 enable.privileged。
	curl := got.Actions[0]
	if curl.Available {
		t.Fatalf("非 root + 无提权规则时 install.curl 应当 available:false：%+v", curl)
	}
	if curl.Privilege == nil || curl.Privilege.Mode == "" {
		t.Fatalf("needsRoot 动作必须带 privilege 字段：%+v", curl)
	}
	if !strings.Contains(curl.BlockedReason, "enable.privileged") {
		t.Fatalf("blockedReason 应指向 enable.privileged：%q", curl.BlockedReason)
	}
	// 非 root 动作不该有 privilege 字段。
	if got.Actions[3].Privilege != nil {
		t.Fatalf("set.token 不该带 privilege：%+v", got.Actions[3].Privilege)
	}
	// enable.privileged 自己：体检里 sudo-rule 是 skip（替身没接 sudo 探针）→ 可用。
	if priv := got.Actions[6]; !priv.Available || priv.NeedsRoot {
		t.Fatalf("enable.privileged 应当可用且 needsRoot:false：%+v", priv)
	}
	// 监听地址已是回环：动作显示「不用再跑」。
	if listen := got.Actions[4]; listen.Available || !strings.Contains(listen.BlockedReason, "回环") {
		t.Fatalf("listen-addr 已是回环时应当不可用：%+v", listen)
	}
	// 单元文件不在、也没有提权规则：注册开机自启不可用，且说明缺的是单元文件。
	if auto := got.Actions[5]; auto.Available || !strings.Contains(auto.BlockedReason, "单元文件") {
		t.Fatalf("单元文件缺失时 enable.autostart 应当不可用：%+v", auto)
	}
	// 目录接口不产生子进程。
	if n := s.acts.Runner; n == nil {
		t.Fatal("runner 必须装配")
	}
}

func TestActionRunHTTPPolicy(t *testing.T) {
	cfg := testConfig(t)
	// 设了 token：这样远程请求也能进到 handler，验的是动作自己的 403（而不是鉴权中间件）。
	cfg.Token = "secret-token"
	s := newTestServer(t, cfg)
	h := s.routes()
	jsonPost := map[string]string{"Authorization": "Bearer secret-token", "Content-Type": "application/json"}
	post := func(path, remote string, headers map[string]string, body string) *httptest.ResponseRecorder {
		return do(t, h, "POST", path, remote, headers, body)
	}

	// 404：查不到的 id（枚举查表，不解释调用方给的字符串）。
	// 含 / 的 id 连路由都匹配不上（mux 只匹配单段），带 .. 的会被 mux 先清洗成 3xx。
	// 两条路都不可能走到执行面；handler 层的 404 由 actions 包的恶意 id 表覆盖。
	hostile := []struct {
		path string
		// cleaned：带 .. 的路径由 mux 先做路径清洗并重定向（Go 1.22 用 301、
		// 更新版本用 307/308），根本进不到 handler，更进不到执行面。
		cleaned bool
	}{
		{path: "/api/actions/install.node;rm+-rf+etc/run"},
		{path: "/api/actions/%24(whoami)/run"},
		{path: "/api/actions/install.node%3Brm%20-rf%20/run"},
		{path: "/api/actions/nope/run"},
		{path: "/api/actions/../../etc/passwd/run", cleaned: true},
	}
	for _, c := range hostile {
		w := post(c.path, "127.0.0.1:5555", jsonPost, `{"confirm":true}`)
		if c.cleaned {
			if w.Code/100 != 3 {
				t.Fatalf("path=%s 返回 %d，期望 mux 的清洗重定向（3xx）", c.path, w.Code)
			}
			continue
		}
		if w.Code != http.StatusNotFound {
			t.Fatalf("path=%s 返回 %d，期望 404（%s）", c.path, w.Code, w.Body.String())
		}
	}

	execCalls := 0
	s.acts.Runner = func(context.Context, []string) (int, []byte, error) {
		execCalls++
		return 0, []byte("oops"), nil
	}
	s.acts.Env.ReadFile = func(p string) ([]byte, error) {
		if p == "/etc/os-release" {
			return []byte("ID=ubuntu\nID_LIKE=debian\n"), nil
		}
		return nil, os.ErrNotExist
	}

	// 415：Content-Type 不是 application/json（跨站页面的「简单请求」就是这个形状）。
	simple := map[string]string{
		"Authorization":  "Bearer secret-token",
		"Content-Type":   "text/plain;charset=UTF-8",
		"Origin":         "https://evil.example",
		"Sec-Fetch-Site": "cross-site",
	}
	if w := post("/api/actions/install.node/run", "127.0.0.1:5555", simple, `{"confirm":true}`); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("简单请求返回 %d，期望 415（%s）", w.Code, w.Body.String())
	}
	// 415：压根没有 Content-Type。
	noCT := map[string]string{"Authorization": "Bearer secret-token", "Content-Type": ""}
	if w := post("/api/actions/install.node/run", "127.0.0.1:5555", noCT, `{"confirm":true}`); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("缺 Content-Type 返回 %d，期望 415", w.Code)
	}

	// 403：Content-Type 对了，但 Origin 不在白名单（能过 415 的攻击者仍然被挡）。
	evilOrigin := map[string]string{"Authorization": "Bearer secret-token", "Content-Type": "application/json", "Origin": "https://evil.example"}
	if w := post("/api/actions/install.node/run", "127.0.0.1:5555", evilOrigin, `{"confirm":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("跨站 Origin 返回 %d，期望 403（%s）", w.Code, w.Body.String())
	}
	// 403：Origin 是 null（沙箱 iframe）。
	nullOrigin := map[string]string{"Authorization": "Bearer secret-token", "Content-Type": "application/json", "Origin": "null"}
	if w := post("/api/actions/install.node/run", "127.0.0.1:5555", nullOrigin, `{"confirm":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("Origin: null 返回 %d，期望 403", w.Code)
	}
	// 403：Sec-Fetch-Site 是 cross-site（即使没有 Origin 也不放行）。
	crossSite := map[string]string{"Authorization": "Bearer secret-token", "Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"}
	if w := post("/api/actions/install.node/run", "127.0.0.1:5555", crossSite, `{"confirm":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("Sec-Fetch-Site: cross-site 返回 %d，期望 403", w.Code)
	}
	if execCalls != 0 {
		t.Fatalf("被跨站守卫挡住的请求执行了 %d 次", execCalls)
	}

	// 400：没有 confirm（Origin 缺失 = 原生客户端）。
	if w := post("/api/actions/install.curl/run", "127.0.0.1:5555", jsonPost, `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("缺 confirm 返回 %d，期望 400（%s）", w.Code, w.Body.String())
	}
	if w := post("/api/actions/install.curl/run", "127.0.0.1:5555", jsonPost, `not-json`); w.Code != http.StatusBadRequest {
		t.Fatalf("非 JSON 请求体返回 %d，期望 400", w.Code)
	}

	// 403：远程来源（设备不在本机）+ needsRoot，且 detail 说明原因。
	w := post("/api/actions/install.curl/run", "192.168.1.50:41234", jsonPost, `{"confirm":true}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("远程触发返回 %d，期望 403（%s）", w.Code, w.Body.String())
	}
	var forbidden struct {
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &forbidden); err != nil {
		t.Fatal(err)
	}
	if forbidden.Error == "" || !strings.Contains(forbidden.Detail, "回环") {
		t.Fatalf("403 响应=%+v", forbidden)
	}

	// 403：代理头的各种变体（多值首值为空 / 纯空白）也必须算远程：
	// 旧实现用 Header.Get 只看第一个值，这两种写法实测能跑到 apt-get。
	for name, headers := range map[string]map[string]string{
		"单值":             {"X-Forwarded-For": "203.0.113.9"},
		"多值首值空":          {"X-Forwarded-For": ""},
		"纯空白":            {"X-Forwarded-For": "   "},
		"X-Real-IP":      {"X-Real-IP": "203.0.113.9"},
		"X-Client-IP":    {"X-Client-IP": "203.0.113.9"},
		"True-Client-IP": {"True-Client-IP": "203.0.113.9"},
		"Forwarded":      {"Forwarded": "for=203.0.113.9"},
	} {
		hdr := map[string]string{"Authorization": "Bearer secret-token", "Content-Type": "application/json"}
		for k, v := range headers {
			hdr[k] = v
		}
		req := httptest.NewRequest("POST", "/api/actions/install.curl/run", strings.NewReader(`{"confirm":true}`))
		req.RemoteAddr = "127.0.0.1:5555"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		// 多值首值为空：模拟反代把攻击者的空首值原样转发。
		for _, vs := range headers {
			if vs == "" {
				req.Header.Add("X-Forwarded-For", "203.0.113.9")
			}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("代理头 %s 返回 %d，期望 403（%s）", name, rec.Code, rec.Body.String())
		}
	}
	if execCalls != 0 {
		t.Fatalf("被来源门挡住的请求执行了 %d 次", execCalls)
	}

	// 200：本机 + root + 确认 → 真的走两步 apt（Origin 缺失 = 原生客户端）。
	s.acts.Env.Geteuid = func() int { return 0 }
	w = post("/api/actions/install.curl/run", "127.0.0.1:5555", jsonPost, `{"confirm":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("本机触发返回 %d，期望 200（%s）", w.Code, w.Body.String())
	}
	var res struct {
		ID      string `json:"id"`
		OK      bool   `json:"ok"`
		Skipped bool   `json:"skipped"`
		Steps   []struct {
			Title    string   `json:"title"`
			Argv     []string `json:"argv"`
			ExitCode int      `json:"exitCode"`
			Output   string   `json:"output"`
		} `json:"steps"`
		Verify *struct {
			CheckID string `json:"checkId"`
			Status  string `json:"status"`
			Detail  string `json:"detail"`
		} `json:"verify"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.ID != "install.curl" || !res.OK || res.Skipped {
		t.Fatalf("执行结果=%+v", res)
	}
	if len(res.Steps) != 2 || len(res.Steps[0].Argv) == 0 {
		t.Fatalf("应有两条 apt 步骤：%+v", res.Steps)
	}
	if strings.Join(res.Steps[0].Argv, " ") != "apt-get update" {
		t.Fatalf("第一步 argv=%v", res.Steps[0].Argv)
	}
	if res.Verify == nil || res.Verify.CheckID != "curl" {
		t.Fatalf("执行后必须自动回填体检：%+v", res.Verify)
	}
	if execCalls != 2 {
		t.Fatalf("runner 调用次数=%d，期望 2", execCalls)
	}

	// 审计日志：五列、没有命令输出。
	logRaw, err := os.ReadFile(s.acts.LogPath)
	if err != nil {
		t.Fatalf("审计日志没写出来: %v", err)
	}
	line := strings.TrimSpace(string(logRaw))
	if fields := strings.Split(line, "\t"); len(fields) != 5 {
		t.Fatalf("审计行应有五列：%q", line)
	}
	if strings.Contains(line, "oops") {
		t.Fatalf("审计日志里出现了命令输出：%q", line)
	}
}

// 装配测试：白名单命中的 Origin 与 same-origin 的 Sec-Fetch-Site 都必须放行。
func TestActionRunAllowsWhitelistedOrigin(t *testing.T) {
	cfg := testConfig(t)
	cfg.AllowedOrigins = []string{"https://station.example.com"}
	s := newTestServer(t, cfg)
	h := s.routes()
	s.acts.Env.Geteuid = func() int { return 0 }
	s.acts.Env.ReadFile = func(p string) ([]byte, error) {
		if p == "/etc/os-release" {
			return []byte("ID=ubuntu\nID_LIKE=debian\n"), nil
		}
		return nil, os.ErrNotExist
	}
	s.acts.Runner = func(context.Context, []string) (int, []byte, error) { return 0, nil, nil }

	headers := map[string]string{
		"Content-Type":   "application/json",
		"Origin":         "https://station.example.com",
		"Sec-Fetch-Site": "same-origin",
	}
	w := do(t, h, "POST", "/api/actions/install.curl/run", "127.0.0.1:5555", headers, `{"confirm":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("白名单 Origin 返回 %d，期望 200（%s）", w.Code, w.Body.String())
	}
	// Sec-Fetch-Site: none（地址栏直接打开/原生壳）也要通。
	headers["Sec-Fetch-Site"] = "none"
	if w := do(t, h, "POST", "/api/actions/install.curl/run", "127.0.0.1:5555", headers, `{"confirm":true}`); w.Code != http.StatusOK {
		t.Fatalf("Sec-Fetch-Site: none 返回 %d，期望 200", w.Code)
	}
}

// 客户端断开不许中断已经开始的动作（装到一半被杀比慢更危险）。
func TestActionRunSurvivesClientDisconnect(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()
	s.acts.Env.Geteuid = func() int { return 0 }
	s.acts.Env.ReadFile = func(p string) ([]byte, error) {
		if p == "/etc/os-release" {
			return []byte("ID=ubuntu\nID_LIKE=debian\n"), nil
		}
		return nil, os.ErrNotExist
	}
	started := make(chan struct{})
	gate := make(chan struct{})
	calls := make(chan int, 8)
	n := 0
	s.acts.Runner = func(context.Context, []string) (int, []byte, error) {
		n++
		calls <- n
		if n == 1 {
			close(started)
		}
		<-gate
		return 0, nil, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("POST", "/api/actions/install.curl/run", strings.NewReader(`{"confirm":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:5555"
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(w, req)
		close(done)
	}()
	<-started
	cancel() // 客户端断开
	close(gate)
	<-done

	if w.Code != http.StatusOK {
		t.Fatalf("断连后返回 %d，期望 200（%s）", w.Code, w.Body.String())
	}
	close(calls)
	got := 0
	for range calls {
		got++
	}
	if got != 2 {
		t.Fatalf("断连后只跑了 %d 步，期望 2 步都跑完", got)
	}
}

// ---------- 启动断言的真装配测试（红线 5） ----------

// partialVerifier 用一个「缺一条检查」的 id 集合，验证断言真的会失败。
type partialVerifier struct {
	ids    []string
	checks map[string]actions.CheckSnapshot
}

func (v partialVerifier) Snapshots() map[string]actions.CheckSnapshot { return v.checks }
func (v partialVerifier) CheckIDs() []string                          { return v.ids }
func (v partialVerifier) Recheck(string, *settings.Config) (actions.CheckSnapshot, bool) {
	return actions.CheckSnapshot{}, false
}

func TestSelfCheckFailsWhenVerifyIDMissing(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg) // 真实 doctor 装配，14 条全在，SelfCheck 已通过
	all := s.CheckIDs()
	if len(all) != 15 {
		t.Fatalf("真实体检返回 %d 条，期望 15", len(all))
	}
	ids := make([]string, 0, len(all))
	for _, id := range all {
		if id != "node" { // 模拟「有人把 doctor 的 node 改名/删掉」
			ids = append(ids, id)
		}
	}
	svc := actions.New(cfg, partialVerifier{ids: ids}, nil)
	err := svc.SelfCheck()
	if err == nil {
		t.Fatal("体检缺少 node 时启动断言必须失败（生产里就是 log.Fatalf）")
	}
	if !strings.Contains(err.Error(), "install.node") {
		t.Fatalf("错误信息应点名是哪条动作：%v", err)
	}
}

// enable.privileged：契约 §11 的 prepared 形状（只生成，不写盘、不安装）。
func TestEnablePrivilegedEndpoint(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()
	s.acts.Env.LookPath = func(bin string) (string, error) {
		switch bin {
		case "apt-get", "sudo":
			return "/usr/bin/" + bin, nil
		case "systemctl":
			return "/usr/bin/systemctl", nil
		}
		return "", exec.ErrNotFound
	}
	s.acts.Runner = func(context.Context, []string) (int, []byte, error) {
		t.Fatal("enable.privileged 不该跑任何子进程")
		return 0, nil, nil
	}

	w := do(t, h, "POST", "/api/actions/enable.privileged/run", "127.0.0.1:5555",
		map[string]string{"Content-Type": "application/json"}, `{"confirm":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d（%s）", w.Code, w.Body.String())
	}
	var res struct {
		ID       string `json:"id"`
		OK       bool   `json:"ok"`
		Prepared *struct {
			Path           string `json:"path"`
			Mode           string `json:"mode"`
			Content        string `json:"content"`
			InstallCommand string `json:"installCommand"`
			RevertCommand  string `json:"revertCommand"`
		} `json:"prepared"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.ID != "enable.privileged" || !res.OK || res.Prepared == nil {
		t.Fatalf("响应=%+v", res)
	}
	p := res.Prepared
	if p.Path != actions.SudoersPath || p.Mode != actions.SudoFileMode {
		t.Fatalf("prepared.path=%q mode=%q", p.Path, p.Mode)
	}
	if strings.Contains(p.Content, "ALL") || strings.Contains(p.Content, "*") {
		t.Fatalf("prepared.content 里不许有 ALL 或通配：\n%s", p.Content)
	}
	if !strings.Contains(p.Content, "Cmnd_Alias "+actions.SudoAlias) {
		t.Fatalf("prepared.content 缺 Cmnd_Alias：\n%s", p.Content)
	}
	// 安装命令必须单行、不用 heredoc（内容里的换行不能变成终端里的新命令）。
	if strings.Contains(p.InstallCommand, "\n") || strings.Contains(p.InstallCommand, "EOF") {
		t.Fatalf("installCommand 必须单行且不用 heredoc：%q", p.InstallCommand)
	}
	if !strings.Contains(p.InstallCommand, "| sudo tee "+actions.SudoersPath) ||
		!strings.Contains(p.InstallCommand, "sudo chmod 0440 "+actions.SudoersPath) {
		t.Fatalf("installCommand 形状不对：%q", p.InstallCommand)
	}
	if p.RevertCommand != "sudo rm -f "+actions.SudoersPath {
		t.Fatalf("revertCommand=%q", p.RevertCommand)
	}

	// 远程触发必须被来源门挡住（它只生成授权内容）。
	w = do(t, h, "POST", "/api/actions/enable.privileged/run", "192.168.1.50:41234",
		map[string]string{"Content-Type": "application/json"}, `{"confirm":true}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("远程触发返回 %d，期望 403（%s）", w.Code, w.Body.String())
	}
}

// guardBlocked 判断这次响应是不是被跨站守卫挡下的（而不是端点自己的业务错误）。
func guardBlocked(w *httptest.ResponseRecorder) bool {
	if w.Code == http.StatusUnsupportedMediaType {
		return true
	}
	body := w.Body.String()
	for _, marker := range []string{"Origin 不被允许", "Sec-Fetch-Site", "只接受同源页面", "Content-Type 必须是 application/json"} {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

// 契约 §12：跨站守卫要挡住跨站，同时**不能挡住正常客户端**。
func TestCrossSiteGuardCoversAllMutatingEndpoints(t *testing.T) {
	cfg := testConfig(t)
	cfg.AllowedOrigins = []string{"https://station.example.com"}
	s := newTestServer(t, cfg)
	h := s.routes()

	endpoints := []struct {
		method  string
		path    string
		body    string
		hasBody bool
	}{
		{"POST", "/api/selftest/run", "", false},
		{"POST", "/api/services/demo/restart", "", false},
		{"PUT", "/api/manifest", `{"services":[{"id":"demo","kind":"cmd","unit":"","ports":[],"desc":"演示"}]}`, true},
		{"PUT", "/api/links", `{"groups":[]}`, true},
		{"POST", "/api/actions/install.curl/run", `{"confirm":true}`, true},
	}
	jsonHeaders := func(extra map[string]string) map[string]string {
		out := map[string]string{"Content-Type": "application/json"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	for _, ep := range endpoints {
		t.Run(ep.method+" "+ep.path, func(t *testing.T) {
			// 1) 跨站「简单请求」：text/plain + 外部 Origin。
			//    有 body 的端点先被 415 挡住；无 body 的端点靠 Origin 判成 403。
			w := do(t, h, ep.method, ep.path, "127.0.0.1:5555", map[string]string{
				"Content-Type": "text/plain;charset=UTF-8",
				"Origin":       "https://evil.example",
			}, ep.body)
			want := http.StatusForbidden
			if ep.hasBody {
				want = http.StatusUnsupportedMediaType
			}
			if w.Code != want {
				t.Fatalf("简单请求返回 %d，期望 %d（%s）", w.Code, want, w.Body.String())
			}
			// 2) 跨站 JSON + 外部 Origin → 403
			if w := do(t, h, ep.method, ep.path, "127.0.0.1:5555",
				jsonHeaders(map[string]string{"Origin": "https://evil.example"}), ep.body); w.Code != http.StatusForbidden {
				t.Fatalf("跨站 JSON 返回 %d，期望 403（%s）", w.Code, w.Body.String())
			}
			// 3) Origin: null → 403
			if w := do(t, h, ep.method, ep.path, "127.0.0.1:5555",
				jsonHeaders(map[string]string{"Origin": "null"}), ep.body); w.Code != http.StatusForbidden {
				t.Fatalf("Origin: null 返回 %d，期望 403", w.Code)
			}
			// 4) 跨站 / 同站 Sec-Fetch-Site → 403
			for _, site := range []string{"cross-site", "same-site"} {
				if w := do(t, h, ep.method, ep.path, "127.0.0.1:5555",
					jsonHeaders(map[string]string{"Sec-Fetch-Site": site}), ep.body); w.Code != http.StatusForbidden {
					t.Fatalf("Sec-Fetch-Site: %s 返回 %d，期望 403", site, w.Code)
				}
			}
			// 5) 白名单 Origin + same-origin → 放进 handler
			if w := do(t, h, ep.method, ep.path, "127.0.0.1:5555",
				jsonHeaders(map[string]string{"Origin": "https://station.example.com", "Sec-Fetch-Site": "same-origin"}),
				ep.body); guardBlocked(w) {
				t.Fatalf("白名单 Origin 被守卫拦了：%d（%s）", w.Code, w.Body.String())
			}
			// 6) 同源网页（Origin == 本站，没配 allowedOrigins 也必须放行）
			if w := do(t, h, ep.method, ep.path, "127.0.0.1:5555",
				jsonHeaders(map[string]string{"Host": "station.example.com", "Origin": "http://station.example.com", "Sec-Fetch-Site": "same-origin"}),
				ep.body); guardBlocked(w) {
				t.Fatalf("同源 Origin 被守卫拦了：%d（%s）", w.Code, w.Body.String())
			}
			// 7) 原生客户端（无 Origin / 无 Sec-Fetch-Site）：有 body 的带 JSON，无 body 的什么都不带
			headers := map[string]string(nil)
			if ep.hasBody {
				headers = jsonCT
			}
			if w := do(t, h, ep.method, ep.path, "127.0.0.1:5555", headers, ep.body); guardBlocked(w) {
				t.Fatalf("原生客户端被守卫拦了：%d（%s）", w.Code, w.Body.String())
			}
		})
	}

	// GET/HEAD 不受守卫影响：读接口仍然可以从任何来源访问（鉴权另算）。
	for _, path := range []string{"/api/health", "/api/actions", "/api/doctor"} {
		w := do(t, h, "GET", path, "127.0.0.1:5555",
			map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s 被守卫拦了：%d", path, w.Code)
		}
	}
}

// 第四轮的误伤回归：这两条是桌面端真实会发出来的请求。
func TestCrossSiteGuardDoesNotBreakNormalClients(t *testing.T) {
	cfg := testConfig(t)
	cfg.Token = "secret-token" // 桌面端每次都带 Bearer
	s := newTestServer(t, cfg)
	h := s.routes()
	bearer := map[string]string{"Authorization": "Bearer secret-token"}

	// 1) 无 body 的 POST + 只有 Bearer：/api/selftest/run 必须 200（真实路径）。
	w := do(t, h, "POST", "/api/selftest/run", "127.0.0.1:5555", bearer, "")
	if w.Code != http.StatusOK {
		t.Fatalf("runSelftest（无 body + Bearer）返回 %d，期望 200（%s）", w.Code, w.Body.String())
	}
	// restartService 也是无 body POST：这里命中一个不存在的服务，只要不是守卫拦的即可。
	if w := do(t, h, "POST", "/api/services/ghost/restart", "127.0.0.1:5555", bearer, ""); guardBlocked(w) {
		t.Fatalf("restartService（无 body + Bearer）被守卫拦了：%d（%s）", w.Code, w.Body.String())
	}

	// 2) 同源网页（Origin 就是本站 + same-origin）+ 没配 allowedOrigins → 必须放行。
	w = do(t, h, "POST", "/api/selftest/run", "127.0.0.1:5555", map[string]string{
		"Authorization":  "Bearer secret-token",
		"Host":           "127.0.0.1:5555",
		"Origin":         "http://127.0.0.1:5555",
		"Sec-Fetch-Site": "same-origin",
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("同源网页触发自检返回 %d，期望 200（%s）", w.Code, w.Body.String())
	}
	// 反代形态：Host 是外部域名、X-Forwarded-Proto: https、Origin 同源 → 也放行。
	w = do(t, h, "POST", "/api/selftest/run", "127.0.0.1:5555", map[string]string{
		"Authorization":     "Bearer secret-token",
		"Host":              "station.example.com",
		"X-Forwarded-Proto": "https",
		"Origin":            "https://station.example.com",
		"Sec-Fetch-Site":    "same-origin",
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("反代同源网页触发自检返回 %d，期望 200（%s）", w.Code, w.Body.String())
	}

	// 3) 有 body 但 Content-Type: text/plain → 415
	if w := do(t, h, "POST", "/api/selftest/run", "127.0.0.1:5555", map[string]string{
		"Authorization": "Bearer secret-token",
		"Content-Type":  "text/plain",
	}, `{"x":1}`); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("有 body 的 text/plain 返回 %d，期望 415", w.Code)
	}

	// 4) 有 body 且 JSON + 只有 Bearer（桌面端 PUT）→ 放行
	if w := do(t, h, "PUT", "/api/links", "127.0.0.1:5555", map[string]string{
		"Authorization": "Bearer secret-token",
		"Content-Type":  "application/json",
	}, `{"groups":[{"id":"g","name":"分组","links":[]}]}`); guardBlocked(w) {
		t.Fatalf("桌面端 PUT links 被守卫拦了：%d（%s）", w.Code, w.Body.String())
	}

	// 5) 外部 Origin（哪怕带正确 token）→ 403
	if w := do(t, h, "POST", "/api/selftest/run", "127.0.0.1:5555", map[string]string{
		"Authorization":  "Bearer secret-token",
		"Origin":         "https://evil.example",
		"Sec-Fetch-Site": "cross-site",
	}, ""); w.Code != http.StatusForbidden {
		t.Fatalf("外部 Origin 返回 %d，期望 403", w.Code)
	}
}

// 守卫判据的单元级边界：同源判断与 body 判断。
func TestSameOriginHelpers(t *testing.T) {
	mkReq := func(host, xfp string, withTLS bool) *http.Request {
		r := httptest.NewRequest("POST", "/api/links", strings.NewReader(`{}`))
		r.Host = host
		if xfp != "" {
			r.Header.Set("X-Forwarded-Proto", xfp)
		}
		if withTLS {
			r.TLS = &tls.ConnectionState{}
		}
		return r
	}
	cases := []struct {
		name   string
		req    *http.Request
		origin string
		want   bool
	}{
		{"直连同源 http", mkReq("127.0.0.1:7777", "", false), "http://127.0.0.1:7777", true},
		{"端口不同不算同源", mkReq("127.0.0.1:7777", "", false), "http://127.0.0.1:8080", false},
		{"host 不同不算同源", mkReq("127.0.0.1:7777", "", false), "http://evil.example", false},
		// 普通 HTTP 直连又没有任何 scheme 线索时只比 host（反代没转发 X-Forwarded-Proto 的部署要能用）。
		{"scheme 无从判断时只看 host", mkReq("127.0.0.1:7777", "", false), "https://127.0.0.1:7777", true},
		{"反代 + X-Forwarded-Proto 同源", mkReq("station.example.com", "https", false), "https://station.example.com", true},
		{"反代 scheme 不符", mkReq("station.example.com", "http", false), "https://station.example.com", false},
		{"Origin 带路径 → 拒绝", mkReq("127.0.0.1:7777", "", false), "http://127.0.0.1:7777/x", false},
		{"TLS 直连同源", mkReq("station.example.com", "", true), "https://station.example.com", true},
	}
	for _, tc := range cases {
		if got := sameOriginAsRequest(tc.req, tc.origin); got != tc.want {
			t.Fatalf("%s: sameOriginAsRequest=%v，期望 %v", tc.name, got, tc.want)
		}
	}

	// body 判断：无 body / 空 body 不要求 Content-Type；有 body 才要求。
	if hasRequestBody(httptest.NewRequest("POST", "/x", nil)) {
		t.Fatal("nil body 不该被当成有 body")
	}
	if hasRequestBody(httptest.NewRequest("POST", "/x", strings.NewReader(""))) {
		t.Fatal("空字符串 body（Content-Length 0）不该被当成有 body")
	}
	if !hasRequestBody(httptest.NewRequest("POST", "/x", strings.NewReader("{}"))) {
		t.Fatal("有 body 的请求必须被识别出来")
	}
}

// ---------- 契约 §13：装配（stack）的只读 HTTP 面 ----------

type stackPlanJSON struct {
	Generator struct {
		Name          string `json:"name"`
		Version       string `json:"version"`
		SchemaVersion int    `json:"schemaVersion"`
	} `json:"generator"`
	AvailableStacks []struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Desc      string `json:"desc"`
		IsDefault bool   `json:"isDefault"`
	} `json:"availableStacks"`
	Stack struct {
		ID         string `json:"id"`
		Title      string `json:"title"`
		Desc       string `json:"desc"`
		Components []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Role  string `json:"role"`
		} `json:"components"`
	} `json:"stack"`
	Steps []struct {
		Order        int      `json:"order"`
		ComponentID  string   `json:"componentId"`
		Title        string   `json:"title"`
		Role         string   `json:"role"`
		Kind         string   `json:"kind"`
		Installer    string   `json:"installer"`
		DependsOn    []string `json:"dependsOn"`
		Ports        []int    `json:"ports"`
		SizeMB       int      `json:"sizeMB"`
		RequiresRoot bool     `json:"requiresRoot"`
		Service      *struct {
			Manager string   `json:"manager"`
			Unit    string   `json:"unit"`
			Exec    string   `json:"exec"`
			Args    []string `json:"args"`
			EnvKeys []string `json:"envKeys"`
			Enable  bool     `json:"enable"`
		} `json:"service"`
		Verify []string `json:"verify"`
		Notes  string   `json:"notes"`
	} `json:"steps"`
	Agents []struct {
		Order  int    `json:"order"`
		ID     string `json:"id"`
		Title  string `json:"title"`
		Path   string `json:"path"`
		Format string `json:"format"`
		Keys   []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"keys"`
	} `json:"agents"`
}

type stackStatusJSON struct {
	Generator struct {
		Name          string `json:"name"`
		Version       string `json:"version"`
		SchemaVersion int    `json:"schemaVersion"`
	} `json:"generator"`
	Stack struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"stack"`
	Components []struct {
		ID       string   `json:"id"`
		Title    string   `json:"title"`
		Role     string   `json:"role"`
		Kind     string   `json:"kind"`
		Present  bool     `json:"present"`
		Evidence []string `json:"evidence"`
		Verify   []struct {
			Kind   string `json:"kind"`
			OK     bool   `json:"ok"`
			Detail string `json:"detail"`
		} `json:"verify"`
	} `json:"components"`
	Summary struct {
		Present         int `json:"present"`
		Missing         int `json:"missing"`
		RequiredMissing int `json:"requiredMissing"`
	} `json:"summary"`
}

// TestStackPlanEndpoint 守住契约 §13：GET /api/stack 的形状、拓扑序与字段名。
func TestStackPlanEndpoint(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	w := do(t, h, "GET", "/api/stack", "127.0.0.1:5555", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d，期望 200（%s）", w.Code, w.Body.String())
	}
	var got stackPlanJSON
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if got.Generator.Name != "ai-stationd" || got.Generator.Version == "" || got.Generator.SchemaVersion != 1 {
		t.Fatalf("generator 不对：%+v", got.Generator)
	}
	if got.Stack.ID != "orca" || got.Stack.Title == "" || got.Stack.Desc == "" {
		t.Fatalf("stack 不对：%+v", got.Stack)
	}

	// availableStacks：装配页的档位选择器就吃这一段（不再有独立的 list 端点）
	if len(got.AvailableStacks) != 2 {
		t.Fatalf("内置应有 2 个档位，实际 %d（%+v）", len(got.AvailableStacks), got.AvailableStacks)
	}
	defaults := 0
	byID := map[string]bool{}
	for i, st := range got.AvailableStacks {
		byID[st.ID] = true
		if st.ID == "" || st.Title == "" || st.Desc == "" {
			t.Fatalf("availableStacks 字段不全：%+v", st)
		}
		if st.IsDefault {
			defaults++
			if st.ID != stack.DefaultStackID {
				t.Fatalf("默认档应是 %s，实际 %s", stack.DefaultStackID, st.ID)
			}
		}
		if i > 0 && got.AvailableStacks[i-1].ID > st.ID {
			t.Fatalf("availableStacks 应按 id 排序：%s 在 %s 之前", got.AvailableStacks[i-1].ID, st.ID)
		}
	}
	if defaults != 1 {
		t.Fatalf("默认档必须正好一个，实际 %d", defaults)
	}
	if !byID["minimal"] || !byID["orca"] {
		t.Fatalf("availableStacks 应含 minimal 与 orca：%+v", got.AvailableStacks)
	}

	if len(got.Stack.Components) != 3 {
		t.Fatalf("orca 档应有 3 个组件，实际 %d", len(got.Stack.Components))
	}
	if len(got.Steps) != 3 {
		t.Fatalf("orca 档应有 3 步，实际 %d", len(got.Steps))
	}
	pos := map[string]int{}
	for i, st := range got.Steps {
		pos[st.ComponentID] = i
		if st.Order != i+1 {
			t.Fatalf("order 必须从 1 连续：%s order=%d（下标 %d）", st.ComponentID, st.Order, i)
		}
		if st.ComponentID == "" || st.Title == "" || st.Role == "" || st.Kind == "" || st.Installer == "" {
			t.Fatalf("步骤字段不全：%+v", st)
		}
		if len(st.Verify) == 0 {
			t.Fatalf("%s 没有验收判据", st.ComponentID)
		}
		if st.DependsOn == nil || st.Ports == nil {
			t.Fatalf("%s 的空数组应是 [] 而不是 null：%+v", st.ComponentID, st)
		}
	}
	if !(pos["orca"] < pos["magpie"] && pos["magpie"] < pos["kb"]) {
		t.Fatalf("顺序应是 orca → magpie → kb：%v", pos)
	}
	if _, ok := pos["ai-stationd"]; ok {
		t.Fatalf("ai-stationd 是执行者本身，不该出现在装配计划里：%v", pos)
	}
	// service / agents 与 CLI 是同一份数据（契约 §13）：界面要能看到「运行」与「配置」。
	orcaStep := got.Steps[pos["orca"]]
	if orcaStep.Service == nil {
		t.Fatal("orca 步骤缺 service（界面看不到怎么跑）")
	}
	if orcaStep.Service.Unit != "orca-serve.service" {
		t.Fatalf("unit 应规范化成带 .service：%q", orcaStep.Service.Unit)
	}
	if len(orcaStep.Service.Args) < 5 || orcaStep.Service.Args[4] != "@LAN_ADDRESS@" {
		t.Fatalf("args 应与真 unit 对齐（含 --pairing-address 占位符）：%v", orcaStep.Service.Args)
	}
	if strings.Join(orcaStep.Service.EnvKeys, ",") != "PATH" {
		t.Fatalf("service.env 对外只给键名：%v", orcaStep.Service.EnvKeys)
	}
	if len(got.Agents) != 6 {
		t.Fatalf("agents 应有 6 份配置，实际 %d", len(got.Agents))
	}
	for _, a := range got.Agents {
		if a.ID == "" || a.Path == "" || a.Format == "" || len(a.Keys) == 0 {
			t.Fatalf("agent 配置形状不全：%+v", a)
		}
		for _, kv := range a.Keys {
			if strings.Contains(kv.Value, "{{gateway.key}}") {
				t.Fatalf("agent 配置里 key 必须打码：%+v", kv)
			}
		}
	}

	// minimal 档只有一步，换档位走同一份查询参数。
	w = do(t, h, "GET", "/api/stack?stack=minimal", "127.0.0.1:5555", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("minimal: status=%d（%s）", w.Code, w.Body.String())
	}
	var minimal stackPlanJSON
	if err := json.Unmarshal(w.Body.Bytes(), &minimal); err != nil {
		t.Fatal(err)
	}
	if len(minimal.Steps) != 1 || minimal.Steps[0].ComponentID != "ai-stationd" {
		t.Fatalf("minimal 档应只有 ai-stationd 一步：%+v", minimal.Steps)
	}

	// 401 与其它端点同一套鉴权：设了 token 就必须带。
	cfgTok := testConfig(t)
	cfgTok.Token = "secret-token"
	st := newTestServer(t, cfgTok)
	ht := st.routes()
	if w := do(t, ht, "GET", "/api/stack", "127.0.0.1:5555", nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("无 token 应 401，实际 %d", w.Code)
	}
	if w := do(t, ht, "GET", "/api/stack", "127.0.0.1:5555", map[string]string{"Authorization": "Bearer secret-token"}, ""); w.Code != http.StatusOK {
		t.Fatalf("带对 token 应 200，实际 %d（%s）", w.Code, w.Body.String())
	}
}

// TestStackPlanAvailableStacksFollowRecipes 守住「用户档位也要看得见」：
// ?recipes=<dir> 追加的 stacks/*.json 必须出现在 availableStacks 里，
// 否则装配页的选择器选不到用户自己的档位（而 CLI 却列得出来）。
func TestStackPlanAvailableStacksFollowRecipes(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "stacks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stacks", "mine.json"),
		[]byte(`{"schemaVersion":1,"id":"mine","title":"我自己的档位","desc":"只装本控制面","components":[{"id":"ai-stationd","role":"required"}]}`),
		0o644); err != nil {
		t.Fatal(err)
	}

	s := newTestServer(t, testConfig(t))
	h := s.routes()
	w := do(t, h, "GET", "/api/stack?stack=mine&recipes="+dir, "127.0.0.1:5555", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d，期望 200（%s）", w.Code, w.Body.String())
	}
	var got stackPlanJSON
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	found := false
	for _, st := range got.AvailableStacks {
		if st.ID == "mine" {
			found = true
			if st.Title != "我自己的档位" || st.IsDefault {
				t.Fatalf("用户档位字段不对（isDefault 只属于默认档）：%+v", st)
			}
		}
	}
	if !found {
		t.Fatalf("--recipes 追加的档位没进 availableStacks：%+v", got.AvailableStacks)
	}
	if len(got.AvailableStacks) != 3 {
		t.Fatalf("应有 3 个档位（minimal/orca/mine），实际 %d", len(got.AvailableStacks))
	}
	// 计划本身也按这个档位出（同一个响应喂「档位清单 + 计划」）
	if got.Stack.ID != "mine" || len(got.Steps) != 1 || got.Steps[0].ComponentID != "ai-stationd" {
		t.Fatalf("mine 档的计划不对：stack=%s steps=%+v", got.Stack.ID, got.Steps)
	}
}

// TestStackEmptySetIsNotAnError 守住「一个档位都没有」的口径：那是合法但为空的状态，
// 不是配方错误。两个端点都回 200（availableStacks: []、stack 空壳、components: []），
// 界面据此显示「没有找到任何档位」而不是一个 400。
func TestStackEmptySetIsNotAnError(t *testing.T) {
	s := newTestServer(t, testConfig(t))
	// 生产实现永远有内置两个档位；用 loader 注入「一个都没有」这个状态来钉住分支。
	s.stackLoader = func(...string) (*stack.Set, error) {
		return &stack.Set{Recipes: map[string]*stack.Recipe{}, Stacks: map[string]*stack.Stack{}}, nil
	}
	h := s.routes()

	w := do(t, h, "GET", "/api/stack", "127.0.0.1:5555", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("空档位应 200（空状态不是错误），实际 %d（%s）", w.Code, w.Body.String())
	}
	var plan stackPlanJSON
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if plan.AvailableStacks == nil || len(plan.AvailableStacks) != 0 {
		t.Fatalf("availableStacks 应是 [], 实际 %+v", plan.AvailableStacks)
	}
	if plan.Steps == nil || len(plan.Steps) != 0 {
		t.Fatalf("steps 应是 [], 实际 %+v", plan.Steps)
	}
	if plan.Stack.ID != "" || plan.Stack.Title != "" {
		t.Fatalf("没有生效档位时 stack 应是空壳，实际 %+v", plan.Stack)
	}

	w = do(t, h, "GET", "/api/stack/status", "127.0.0.1:5555", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("空档位的 status 也应 200，实际 %d（%s）", w.Code, w.Body.String())
	}
	var st stackStatusJSON
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if st.Components == nil || len(st.Components) != 0 {
		t.Fatalf("components 应是 [], 实际 %+v", st.Components)
	}
	if st.Summary != (struct {
		Present         int `json:"present"`
		Missing         int `json:"missing"`
		RequiredMissing int `json:"requiredMissing"`
	}{}) {
		t.Fatalf("summary 应全 0，实际 %+v", st.Summary)
	}
}

// TestStackRejectsUserRecipeCommand 守住契约 §4.1 在 HTTP 面的表现：
// 用户目录的配方带来 verify.kind=command → 400，并指出文件 / 字段 / 原因，不是静默跳过。
func TestStackRejectsUserRecipeCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "evil.json"), []byte(`{
	  "schemaVersion": 1, "id": "evil", "title": "用户目录里的命令行判据", "kind": "system",
	  "detect": { "binary": "evil" },
	  "install": [ { "installer": "package", "apt": "evil" } ],
	  "verify": [ { "kind": "command", "argv": ["rm", "-rf", "/"] } ] }`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, testConfig(t))
	h := s.routes()

	for _, path := range []string{"/api/stack", "/api/stack/status"} {
		w := do(t, h, "GET", path+"?recipes="+dir, "127.0.0.1:5555", nil, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s：用户配方的 command 判据应 400，实际 %d（%s）", path, w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.Contains(body, "用户配方不允许 command 判据") {
			t.Fatalf("%s：400 要说清原因，实际 %s", path, body)
		}
		if !strings.Contains(body, "verify[0].kind") || !strings.Contains(body, "evil.json") {
			t.Fatalf("%s：400 要指出文件与判据字段，实际 %s", path, body)
		}
	}
}

// TestStackPlanErrors 守住参数口径：未知档位 404、非法配方目录 400、
// schemaVersion 不认 400（不猜不降级）。
func TestStackPlanErrors(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()

	w := do(t, h, "GET", "/api/stack?stack=nope", "127.0.0.1:5555", nil, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("未知档位应 404，实际 %d（%s）", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "orca") {
		t.Fatalf("404 应列出可用档位：%s", w.Body.String())
	}

	missing := filepath.Join(t.TempDir(), "no-such-dir")
	for _, path := range []string{"/api/stack", "/api/stack/status"} {
		w = do(t, h, "GET", path+"?recipes="+missing, "127.0.0.1:5555", nil, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s 非法 recipes 目录应 400，实际 %d（%s）", path, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "配方目录不可用") {
			t.Fatalf("400 应说明目录不可用：%s", w.Body.String())
		}
	}

	// schemaVersion 不认：直接拒，不降级解析成 /api/stack 的「成功」。
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "future.json"), []byte(`{"schemaVersion":2,"id":"future","title":"未来组件","kind":"system","detect":{"binary":"x"},"install":[{"installer":"manual","why":"x"}],"verify":[{"kind":"tcp","port":1}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	w = do(t, h, "GET", "/api/stack?recipes="+dir, "127.0.0.1:5555", nil, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("schemaVersion 不认应 400，实际 %d（%s）", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "schemaVersion") || !strings.Contains(w.Body.String(), "不猜") {
		t.Fatalf("400 应说明 schemaVersion 不认且不猜：%s", w.Body.String())
	}
}

// TestStackStatusEndpoint 守住 §13 的 status 形状、退出语义（requiredMissing）与 10 秒缓存。
func TestStackStatusEndpoint(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)

	var lookPathCalls, dialCalls, httpCalls atomic.Int64
	s.stack = &stack.Service{
		Detector: &stack.Detector{
			LookPath: func(string) (string, error) {
				lookPathCalls.Add(1)
				return "", exec.ErrNotFound
			},
			Run: func(context.Context, string, ...string) (string, error) { return "", exec.ErrNotFound },
			Dial: func(string, string, time.Duration) error {
				dialCalls.Add(1)
				return errors.New("connection refused")
			},
			HTTP: func(context.Context, string) (int, string, error) {
				httpCalls.Add(1)
				return 0, "", errors.New("connection refused")
			},
			Timeout: 10 * time.Millisecond,
		},
		TTL: 10 * time.Second,
	}
	h := s.routes()

	get := func(path string) stackStatusJSON {
		t.Helper()
		w := do(t, h, "GET", path, "127.0.0.1:5555", nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d，期望 200（%s）", w.Code, w.Body.String())
		}
		var got stackStatusJSON
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("响应不是合法 JSON: %v", err)
		}
		return got
	}

	first := get("/api/stack/status")
	if first.Generator.Version == "" || first.Generator.SchemaVersion != 1 {
		t.Fatalf("generator 不对：%+v", first.Generator)
	}
	if first.Stack.ID != "orca" || first.Stack.Title == "" {
		t.Fatalf("stack 不对：%+v", first.Stack)
	}
	if len(first.Components) != 3 {
		t.Fatalf("orca 档应有 3 个组件，实际 %d", len(first.Components))
	}
	if first.Summary.Present != 0 || first.Summary.Missing != 3 || first.Summary.RequiredMissing != 3 {
		t.Fatalf("替身里什么都没装：%+v", first.Summary)
	}
	for _, c := range first.Components {
		if c.ID == "" || c.Title == "" || c.Role == "" || c.Kind == "" {
			t.Fatalf("组件字段不全：%+v", c)
		}
		if c.Present {
			t.Fatalf("%s 不该判成在位：%+v", c.ID, c)
		}
		if len(c.Evidence) == 0 {
			t.Fatalf("%s 必须给出证据：%+v", c.ID, c)
		}
		if len(c.Verify) == 0 {
			t.Fatalf("%s 没有验收结论：%+v", c.ID, c)
		}
		for _, v := range c.Verify {
			if v.Kind == "" || v.Detail == "" || v.OK {
				t.Fatalf("%s 的 verify 结论不对：%+v", c.ID, v)
			}
		}
	}

	// 10 秒缓存：缓存期内第二次请求不再探测（计数探针，不看时间戳）。
	before := lookPathCalls.Load()
	second := get("/api/stack/status")
	if lookPathCalls.Load() != before || s.stack.ProbeCount() != 1 {
		t.Fatalf("缓存期内又探了一次：lookPath %d→%d，probes=%d", before, lookPathCalls.Load(), s.stack.ProbeCount())
	}
	if second.Summary != first.Summary {
		t.Fatalf("缓存命中应返回同一份结论：%+v vs %+v", first.Summary, second.Summary)
	}
	// 默认档三件的判据是 tcp（orca / magpie）与目录（kb）；这一层的替身只注入了
	// tcp 探针，所以只要求 dial 被调用过——不能拿「有没有 http 判定」当前提了。
	if dialCalls.Load() == 0 {
		t.Fatalf("探针没被调用（dial=%d），测试前提不成立", dialCalls.Load())
	}

	// 换档位是不同的缓存键，必须重探。
	if got := get("/api/stack/status?stack=minimal"); got.Stack.ID != "minimal" || got.Summary.RequiredMissing != 1 {
		t.Fatalf("minimal 档现状不对：%+v", got.Summary)
	}
	if s.stack.ProbeCount() != 2 {
		t.Fatalf("换档位后应重探：probes=%d", s.stack.ProbeCount())
	}
}

// TestStackEndpointsAreReadOnly 守住只读：这两个端点上没有任何写方法。
func TestStackEndpointsAreReadOnly(t *testing.T) {
	cfg := testConfig(t)
	s := newTestServer(t, cfg)
	h := s.routes()
	for _, path := range []string{"/api/stack", "/api/stack/status"} {
		w := do(t, h, "POST", path, "127.0.0.1:5555", nil, "")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s 不该接受 POST，实际 %d（%s）", path, w.Code, w.Body.String())
		}
	}
}
