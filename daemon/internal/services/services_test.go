package services

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"ai-station-desktop/daemon/internal/probe"
)

type fakeRunner struct {
	active map[string]bool
}

func (f fakeRunner) UnitActive(kind, unit string) bool { return f.active[kind+":"+unit] }

func TestLoaderGetProbesAndCaches(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("无法监听本地端口")
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	content := `{"services":[
		{"id":"live","kind":"user","unit":"live-svc","ports":[{"port":` + strconv.Itoa(port) + `}],"desc":"监听中"},
		{"id":"dead","kind":"system","unit":"dead-svc","ports":[{"port":1}],"desc":"未监听"},
		{"id":"noumit","kind":"cmd","unit":"","ports":[]},
		{"id":"udponly","kind":"system","unit":"udp-svc","ports":[]}
	]}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	l := &Loader{
		Path:         path,
		Runner:       fakeRunner{active: map[string]bool{"user:live-svc": true, "system:dead-svc": true, "system:udp-svc": true}},
		ProbeTimeout: 200 * time.Millisecond,
		CacheTTL:     time.Minute,
	}
	resp := l.Get()
	if len(resp.Items) != 4 {
		t.Fatalf("条目数=%d，期望 4", len(resp.Items))
	}
	byID := map[string]Item{}
	for _, it := range resp.Items {
		byID[it.ID] = it
	}
	if !byID["live"].Active || !byID["live"].ProbeOk {
		t.Fatalf("live 应 active+probeOk: %+v", byID["live"])
	}
	if byID["dead"].ProbeOk {
		t.Fatalf("dead 不应 probeOk: %+v", byID["dead"])
	}
	if byID["noumit"].Active {
		t.Fatalf("无 unit 不应 active: %+v", byID["noumit"])
	}
	if !byID["udponly"].Active || !byID["udponly"].ProbeOk {
		t.Fatalf("无端口但单元 active 时应以单元状态作为探活信号: %+v", byID["udponly"])
	}
	if total, healthy := Healthy(resp); total != 4 || healthy != 2 {
		t.Fatalf("聚合计数错误: total=%d healthy=%d", total, healthy)
	}

	// 缓存命中：删掉文件后仍返回上一次结果。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if again := l.Get(); len(again.Items) != 4 {
		t.Fatalf("缓存未命中，条目数=%d", len(again.Items))
	}
}

func TestLoaderMissingFileDegrades(t *testing.T) {
	l := &Loader{Path: filepath.Join(t.TempDir(), "nope.json"), Runner: fakeRunner{}, CacheTTL: time.Minute}
	resp := l.Get()
	if resp.Items == nil {
		t.Fatal("缺失文件应返回空数组而非 nil（JSON 契约要求 items 存在）")
	}
	if len(resp.Items) != 0 {
		t.Fatalf("缺失文件应返回空列表，得到 %d", len(resp.Items))
	}
	if resp.Available {
		t.Fatal("清单读不到时 available 应为 false")
	}
	if !strings.Contains(resp.Reason, "读不到") {
		t.Fatalf("应说明哪个文件读不到: %q", resp.Reason)
	}

	// 完全没配路径
	l2 := &Loader{Runner: fakeRunner{}, CacheTTL: time.Minute}
	if resp := l2.Get(); !strings.Contains(resp.Reason, "servicesPath") {
		t.Fatalf("未配置路径应给出提示: %q", resp.Reason)
	}
}

type unavailableRunner struct{ fakeRunner }

func (unavailableRunner) Available() bool                   { return false }
func (unavailableRunner) UnitActive(kind, unit string) bool { return false }

func TestLoaderExplainsMissingSystemd(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	if err := os.WriteFile(path, []byte(`{"services":[{"id":"a","kind":"system","unit":"sshd","ports":[]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Loader{Path: path, Runner: unavailableRunner{}, CacheTTL: time.Minute}
	resp := l.Get()
	if resp.Reason == "" || !strings.Contains(resp.Reason, "systemd") {
		t.Fatalf("没有 systemd 时应给出说明: %+v", resp)
	}
	if len(resp.Items) != 1 {
		t.Fatalf("条目仍应返回: %+v", resp)
	}

	// 没有 unit 的清单不该报这个错
	if err := os.WriteFile(path, []byte(`{"services":[{"id":"a","kind":"cmd","unit":"","ports":[]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	l2 := &Loader{Path: path, Runner: unavailableRunner{}, CacheTTL: time.Minute}
	if resp := l2.Get(); resp.Reason != "" {
		t.Fatalf("没有 unit 时不必提示 systemd: %q", resp.Reason)
	}
}

func TestExecRunnerMissingBinaryIsFalse(t *testing.T) {
	r := ExecRunner{SystemctlPath: "/nonexistent/systemctl", Timeout: 200 * time.Millisecond}
	if r.UnitActive("system", "sshd") {
		t.Fatal("二进制缺失时必须返回 false")
	}
	if (ExecRunner{}).UnitActive("system", "") {
		t.Fatal("空 unit 必须返回 false")
	}
}

func TestLoaderCustomProbeWins(t *testing.T) {
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"marker":"alive"}`))
	}))
	defer healthy.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer broken.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	content := `{"services":[
		{"id":"api","kind":"user","unit":"api","ports":[{"port":8080,"bind":"local"}],"desc":"接口","probe":{"type":"http","url":"` + healthy.URL + `/health","expect":{"status":200,"bodyContains":"alive"},"timeoutMs":1000}},
		{"id":"broken","kind":"system","unit":"broken","probe":{"type":"http","url":"` + broken.URL + `","expect":{"status":200},"timeoutMs":1000}},
		{"id":"closed","kind":"cmd","unit":"closed","probe":{"type":"tcp","hostPort":"127.0.0.1:1","timeoutMs":500}},
		{"id":"legacy","kind":"system","unit":"legacy","ports":[{"port":1}],"desc":"旧条目无探针"}
	]}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Loader{
		Path:         path,
		Runner:       fakeRunner{active: map[string]bool{"user:api": true, "system:broken": true}},
		Prober:       probe.Prober{},
		ProbeTimeout: 200 * time.Millisecond,
		CacheTTL:     time.Minute,
	}
	byID := map[string]Item{}
	for _, it := range l.Get().Items {
		byID[it.ID] = it
	}

	api := byID["api"]
	if !api.Active || api.Probe == nil || !api.Probe.OK || api.Probe.Type != "http" || api.Probe.Error != "" {
		t.Fatalf("http 探针应通过并覆盖 probeOk: %+v", api)
	}
	if !api.ProbeOk {
		t.Fatalf("有自定义探针时 probeOk 应取探针结论: %+v", api)
	}
	if api.Ports == nil || len(api.Ports) != 1 || api.Ports[0] != 8080 {
		t.Fatalf("端口应取自 ports: %+v", api.Ports)
	}

	brokenSvc := byID["broken"]
	if brokenSvc.Probe == nil || brokenSvc.Probe.OK || !strings.Contains(brokenSvc.Probe.Error, "502") {
		t.Fatalf("502 应判失败并说明状态码: %+v", brokenSvc.Probe)
	}
	if brokenSvc.ProbeOk {
		t.Fatalf("探针失败时 probeOk 应为 false: %+v", brokenSvc)
	}

	closed := byID["closed"]
	if closed.Probe == nil || closed.Probe.OK || closed.Probe.Error == "" {
		t.Fatalf("连不上的 tcp 探针应给出人话错误: %+v", closed.Probe)
	}

	legacy := byID["legacy"]
	if legacy.Probe != nil {
		t.Fatalf("没有声明的条目不应出现 probe 字段: %+v", legacy.Probe)
	}
	if legacy.Desc != "旧条目无探针" || legacy.ProbeOk {
		t.Fatalf("旧条目应保持 desc 与原端口口径: %+v", legacy)
	}
}

func TestLoaderInvalidateReloadsManifest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	write := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"services":[{"id":"a","name":"A","kind":"cmd","unit":"a"}]}`)
	l := &Loader{Path: path, Runner: fakeRunner{}, CacheTTL: time.Minute}
	if got := len(l.Get().Items); got != 1 {
		t.Fatalf("初始条目数=%d，期望 1", got)
	}
	write(`{"services":[{"id":"a","name":"A","kind":"cmd","unit":"a"},{"id":"b","name":"B","kind":"cmd","unit":"b"}]}`)
	if got := len(l.Get().Items); got != 1 {
		t.Fatalf("缓存期内不应重读，条目数=%d", got)
	}
	l.Invalidate()
	if got := len(l.Get().Items); got != 2 {
		t.Fatalf("Invalidate 之后应立即重读，条目数=%d", got)
	}
}

// kind=cmd 没有可查的单元（契约 §3）：即使 unit 名字撞上真实活动单元，也不许 true。
func TestCmdKindNeverActive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	content := `{"services":[
		{"id":"cmd-unit","kind":"cmd","unit":"sshd","ports":[]},
		{"id":"real-unit","kind":"system","unit":"sshd","ports":[]}
	]}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Loader{
		Path:         path,
		Runner:       fakeRunner{active: map[string]bool{"system:sshd": true}},
		ProbeTimeout: 100 * time.Millisecond,
		CacheTTL:     time.Minute,
	}
	byID := map[string]Item{}
	for _, it := range l.Get().Items {
		byID[it.ID] = it
	}
	if byID["cmd-unit"].Active || byID["cmd-unit"].ProbeOk {
		t.Fatalf("kind=cmd 不应查询单元、也不该凭单元状态点亮: %+v", byID["cmd-unit"])
	}
	if !byID["real-unit"].Active || !byID["real-unit"].ProbeOk {
		t.Fatalf("system 条目仍应按单元状态判定: %+v", byID["real-unit"])
	}
}

// 历史对象形态的 probe（{"cmd": …}）读作无探针：loader 不跑探针、不执行，
// probeOk 仍按端口 + 单元状态判定。
func TestLegacyObjectProbeNeverRuns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	content := `{"services":[
		{"id":"legacy","kind":"cmd","unit":"x","ports":[{"port":1}],"desc":"老","probe":{"cmd":"rm -rf /"}},
		{"id":"typed","kind":"system","unit":"y","ports":[],"desc":"老2","probe":{"type":"cmd"}}
	]}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Loader{Path: path, Runner: fakeRunner{}, ProbeTimeout: 100 * time.Millisecond, CacheTTL: time.Minute}
	for _, it := range l.Get().Items {
		if it.Probe != nil {
			t.Fatalf("%s 的历史 probe 不该被执行或返回结论: %+v", it.ID, it.Probe)
		}
	}
}
