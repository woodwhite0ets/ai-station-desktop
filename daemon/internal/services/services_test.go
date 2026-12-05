package services

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseInventoryBothShapes(t *testing.T) {
	// 契约实际用的形态：ports 是 {port,bind} 对象数组。
	obj := []byte(`{"services":[
		{"id":"ssh","kind":"system","unit":"sshd","ports":[{"port":22,"bind":"lan"}],"desc":"SSH"},
		{"id":"wg","kind":"system","unit":"wg-quick@wg0","ports":[]}
	]}`)
	items, err := ParseInventory(obj)
	if err != nil {
		t.Fatalf("解析对象形态失败: %v", err)
	}
	if len(items) != 2 || items[0].ID != "ssh" || items[0].Kind != "system" {
		t.Fatalf("解析结果异常: %+v", items)
	}

	// 裸数组形态也要容忍。
	arr := []byte(`[{"id":"a","ports":[8080]}]`)
	items, err = ParseInventory(arr)
	if err != nil || len(items) != 1 {
		t.Fatalf("解析数组形态失败: %v %+v", err, items)
	}

	if _, err := ParseInventory([]byte(`{bad json`)); err == nil {
		t.Fatal("非法 JSON 应当报错")
	}
}

func TestParsePort(t *testing.T) {
	cases := map[string]struct {
		want int
		ok   bool
	}{
		`22`:                         {22, true},
		`{"port":8080,"bind":"lan"}`: {8080, true},
		`{"port":0}`:                 {0, false},
		`0`:                          {0, false},
		`"22"`:                       {0, false},
	}
	for raw, want := range cases {
		got, ok := parsePort(json.RawMessage(raw))
		if ok != want.ok || got != want.want {
			t.Fatalf("parsePort(%s)=%d,%v，期望 %d,%v", raw, got, ok, want.want, want.ok)
		}
	}
}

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
