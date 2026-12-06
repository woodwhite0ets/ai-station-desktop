package actions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"ai-station-desktop/daemon/internal/doctor"
	"ai-station-desktop/daemon/internal/settings"
)

// ---------- 替身 ----------

type fakeVerifier struct {
	mu        sync.Mutex
	checks    map[string]CheckSnapshot
	rechecked []string
}

func (f *fakeVerifier) Snapshots() map[string]CheckSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]CheckSnapshot, len(f.checks))
	for k, v := range f.checks {
		out[k] = v
	}
	return out
}

func (f *fakeVerifier) CheckIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.checks))
	for k := range f.checks {
		ids = append(ids, k)
	}
	return ids
}

func (f *fakeVerifier) Recheck(id string, _ *settings.Config) (CheckSnapshot, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rechecked = append(f.rechecked, id)
	ck, ok := f.checks[id]
	return ck, ok
}

type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	fn    func(ctx context.Context, argv []string) (int, []byte, error)
}

func (f *fakeRunner) run(ctx context.Context, argv []string) (int, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fixture(argv...))
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, argv)
	}
	return 0, nil, nil
}

func (f *fakeRunner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeRunner) called() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.calls))
	copy(out, f.calls)
	return out
}

// fakeSystemPath 用确定性的「root 所有的系统路径」替身，让测试不依赖宿主机上真的有什么：
// 目录链 / /usr /usr/bin /usr/local/bin /opt 都是 root:root 0755，里面的文件是 root:root 0755。
func fakeSystemPath(p string) (os.FileInfo, bool) {
	switch p {
	case "/", "/usr", "/usr/local", "/usr/local/bin", "/usr/bin", "/opt", systemdRunDirPath:
		return rootInfo{dir: true, mode: os.ModeDir | 0o755, uid: 0}, true
	}
	for _, prefix := range []string{"/usr/bin/", "/usr/local/bin/", "/opt/"} {
		if strings.HasPrefix(p, prefix) && !strings.Contains(p[len(prefix):], "/") {
			return rootInfo{mode: 0o755, uid: 0}, true
		}
	}
	return nil, false
}

// rootInfo 是可控 uid / mode 的 FileInfo（所有权校验要用）。
type rootInfo struct {
	dir  bool
	mode os.FileMode
	uid  uint32
}

func (r rootInfo) Name() string       { return "x" }
func (r rootInfo) Size() int64        { return 4096 }
func (r rootInfo) Mode() os.FileMode  { return r.mode }
func (r rootInfo) ModTime() time.Time { return time.Time{} }
func (r rootInfo) IsDir() bool        { return r.dir }
func (r rootInfo) Sys() any           { return &syscall.Stat_t{Uid: r.uid} }

type fakeDirInfo struct{}

func (fakeDirInfo) Name() string       { return "systemd" }
func (fakeDirInfo) Size() int64        { return 0 }
func (fakeDirInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (fakeDirInfo) ModTime() time.Time { return time.Time{} }
func (fakeDirInfo) IsDir() bool        { return true }
func (fakeDirInfo) Sys() any           { return nil }

// defaultChecks 是一份「什么都还差」的体检：每个动作的 verifyCheckId 都在 warn / ok 上。
func defaultChecks() map[string]CheckSnapshot {
	return map[string]CheckSnapshot{
		"curl":        {ID: "curl", Title: "curl 或 wget 可用", Status: "warn", Detail: "PATH 里没有 curl 也没有 wget"},
		"node":        {ID: "node", Title: "Node.js 可用", Status: "warn", Detail: "PATH 里没有 node"},
		"git":         {ID: "git", Title: "git 可用", Status: "warn", Detail: "PATH 里没有 git"},
		"token":       {ID: "token", Title: "访问令牌（跨机访问必需）", Status: "warn", Detail: "回环 + 无 token"},
		"listen-addr": {ID: "listen-addr", Title: "监听地址收敛到回环", Status: "ok", Detail: "监听 127.0.0.1:7777"},
		"systemd":     {ID: "systemd", Title: "systemd 可用（服务状态可判定）", Status: "ok", Detail: "systemd 可用"},
		// 基线：用户已经装过提权规则（没有它，需要 root 的四个动作会以「没有可用的提权规则」挡住）。
		"sudo-rule": {ID: "sudo-rule", Title: "提权规则（sudoers 片段）", Status: "ok", Code: "installed",
			Detail: "提权规则已装（/etc/sudoers.d/ai-stationd，sha256 0123456789abcdef…）：sudo -n 只允许 5 条固定命令"},
	}
}

type harness struct {
	t        *testing.T
	dir      string
	cfgPath  string
	svc      *Service
	runner   *fakeRunner
	verifier *fakeVerifier
}

// newHarness 装配一个「Debian + 已装什么都没装 + 以 root 跑 + 有 systemd」的确定性环境。
// 每个测试再按需改 Env 或体检结论。
func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := settings.Defaults()
	cfg.Path = cfgPath
	cfg.Addr = "127.0.0.1:7777"
	cfg.Token = ""

	h := &harness{t: t, dir: dir, cfgPath: cfgPath, runner: &fakeRunner{}, verifier: &fakeVerifier{checks: defaultChecks()}}
	svc := New(cfg, h.verifier, h.runner.run)
	svc.LogPath = filepath.Join(dir, "actions.log")
	svc.StepTimeout = 2 * time.Second
	svc.TotalTimeout = 5 * time.Second
	svc.Env = Env{
		LookPath: func(bin string) (string, error) {
			if bin == systemctlBin {
				return "/usr/bin/systemctl", nil
			}
			return "", exec.ErrNotFound
		},
		ReadFile: func(p string) ([]byte, error) {
			if p == osReleasePath {
				return []byte("PRETTY_NAME=\"Ubuntu 24.04 LTS\"\nID=ubuntu\nID_LIKE=debian\n"), nil
			}
			return os.ReadFile(p)
		},
		Stat: func(p string) (os.FileInfo, error) {
			if fi, ok := fakeSystemPath(p); ok {
				return fi, nil
			}
			return os.Stat(p)
		},
		Lstat: func(p string) (os.FileInfo, error) {
			if fi, ok := fakeSystemPath(p); ok {
				return fi, nil
			}
			return os.Lstat(p)
		},
		// 默认「没有符号链接」；符号链接相关用例自己覆盖。
		EvalSymlinks: func(p string) (string, error) { return p, nil },
		Geteuid:      func() int { return 0 },
		Getenv:       func(string) string { return "" },
		LookupUser: func() (string, string, string, string, error) {
			return "tester", "1000", "/home/tester", "tester", nil
		},
		Executable: func() (string, error) { return "/opt/ai-stationd/ai-stationd", nil },
		Rand:       bytes.NewReader(bytes.Repeat([]byte{0x0f}, 64)),
		Now:        func() time.Time { return time.Date(2026, 12, 6, 21, 4, 11, 0, time.UTC) },
		UnitPath:   filepath.Join(dir, "ai-stationd.service"),
	}
	h.svc = svc
	return h
}

func (h *harness) local() Source { return Source{Addr: "127.0.0.1:54321"} }

// sudoBins 只解析 sudo / apt-get / systemctl：curl/node/git 仍然「没装」，
// 这样需要 root 的安装动作才真的会去执行（并走 sudo 前缀）。
func sudoBins() func(string) (string, error) {
	return func(bin string) (string, error) {
		switch bin {
		case "sudo", "apt-get":
			return "/usr/bin/" + bin, nil
		case "systemctl":
			return "/usr/bin/systemctl", nil
		}
		return "", exec.ErrNotFound
	}
}

// pkgBins 只解析包管理器与 systemctl（curl/node/git 仍然没装）。
func pkgBins() func(string) (string, error) {
	return func(bin string) (string, error) {
		switch bin {
		case "apt-get", "pacman", "dnf", "systemctl", "sudo":
			return "/usr/bin/" + bin, nil
		}
		return "", exec.ErrNotFound
	}
}

// debianBins 是「Debian 机器上该有的绝对路径」替身（规则渲染与 sudo 执行都用它）。
func debianBins() func(string) (string, error) {
	return func(bin string) (string, error) {
		switch bin {
		case "apt-get", "pacman", "dnf", "git", "curl", "node", "sudo":
			return "/usr/bin/" + bin, nil
		case "systemctl":
			return "/usr/bin/systemctl", nil
		}
		return "", exec.ErrNotFound
	}
}

// setCfg 改服务手里的配置快照（测试里模拟「配置文件里已经是 0.0.0.0」这类现场）。
func (h *harness) setCfg(mut func(*settings.Config)) {
	h.svc.mu.Lock()
	defer h.svc.mu.Unlock()
	mut(&h.svc.cfg)
}

func (h *harness) run(id string) (Result, *Failure) {
	h.t.Helper()
	res, err := h.svc.Run(context.Background(), id, h.local())
	if err != nil {
		var f *Failure
		if !errors.As(err, &f) {
			h.t.Fatalf("Run(%s) 返回了非 *Failure 的错误: %v", id, err)
		}
		return Result{}, f
	}
	return res, nil
}

func (h *harness) view(id string) Action {
	h.t.Helper()
	for _, a := range h.svc.Catalog().Actions {
		if a.ID == id {
			return a
		}
	}
	h.t.Fatalf("目录里没有 %s", id)
	return Action{}
}

// ---------- 1. 目录完整性 ----------

func TestCatalogShape(t *testing.T) {
	h := newHarness(t)
	resp := h.svc.Catalog()
	if resp.Running != nil {
		t.Fatalf("空闲时 running 必须是 null，实际 %+v", resp.Running)
	}
	want := []struct {
		id        string
		group     string
		needsRoot bool
		restart   bool
		check     string
	}{
		{"install.curl", GroupDeps, true, false, "curl"},
		{"install.node", GroupDeps, true, false, "node"},
		{"install.git", GroupDeps, true, false, "git"},
		{"set.token", GroupConfig, false, true, "token"},
		{"set.listen-loopback", GroupConfig, false, true, "listen-addr"},
		{"enable.autostart", GroupConfig, true, false, "systemd"},
		{"enable.privileged", GroupConfig, false, false, "sudo-rule"},
	}
	if len(resp.Actions) != len(want) {
		t.Fatalf("动作数=%d，期望 %d", len(resp.Actions), len(want))
	}
	for i, w := range want {
		got := resp.Actions[i]
		if got.ID != w.id || got.Group != w.group || got.NeedsRoot != w.needsRoot ||
			got.RequiresRestart != w.restart || got.VerifyCheckID != w.check {
			t.Fatalf("第 %d 项=%+v，期望 id=%s group=%s needsRoot=%v restart=%v check=%s",
				i, got, w.id, w.group, w.needsRoot, w.restart, w.check)
		}
		if got.Title == "" || got.Summary == "" {
			t.Fatalf("%s 字段不全：%+v", got.ID, got)
		}
		if got.Available == (got.BlockedReason != "") {
			t.Fatalf("%s 的 available 与 blockedReason 不自洽：%+v", got.ID, got)
		}
		if got.DependsOn == nil {
			t.Fatalf("%s 的 dependsOn 不能是 null", got.ID)
		}
		if len(got.DependsOn) != 0 {
			t.Fatalf("%s 的 dependsOn 在 v1 必须为空", got.ID)
		}
	}
	// 目录接口绝不产生子进程（幂等判定只读 PATH / 配置文件）。
	if n := h.runner.count(); n != 0 {
		t.Fatalf("GET /api/actions 产生了 %d 次子进程调用", n)
	}
}

// 红线 5：每个 verifyCheckId 都必须真的在 doctor 的 14 条里。
func TestVerifyChecksExistInDoctor(t *testing.T) {
	ids := realDoctorIDs(t)
	if len(ids) != 15 {
		t.Fatalf("体检返回了 %d 条检查，期望 15：%v", len(ids), ids)
	}
	if err := ValidateVerifyIDs(ids); err != nil {
		t.Fatalf("动作引用了体检里没有的检查: %v", err)
	}
	// 去掉 node 就必须报错（证明断言真的在查表，不是永远通过）。
	without := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "node" {
			without = append(without, id)
		}
	}
	err := ValidateVerifyIDs(without)
	if err == nil {
		t.Fatal("体检里没有 node 时应当报错")
	}
	if !strings.Contains(err.Error(), "install.node → node") {
		t.Fatalf("错误信息应点名是哪条动作：%v", err)
	}
	if err := ValidateVerifyIDs(nil); err == nil {
		t.Fatal("体检为空时应当报错")
	}
}

func TestSelfCheck(t *testing.T) {
	h := newHarness(t)
	if err := h.svc.SelfCheck(); err != nil {
		t.Fatalf("替身体检包含全部六条依据，不该报错: %v", err)
	}
	h.verifier.checks = map[string]CheckSnapshot{"curl": {ID: "curl", Status: "warn"}}
	if err := h.svc.SelfCheck(); err == nil {
		t.Fatal("体检缺项时 SelfCheck 必须失败")
	}
}

// realDoctorIDs 用确定性探针跑一遍真实的 doctor（零子进程），拿到 14 条 id。
func realDoctorIDs(t *testing.T) []string {
	t.Helper()
	checker := &doctor.Checker{
		Cfg: settings.Defaults(),
		Probes: doctor.Probes{
			GOOS: "linux", GOARCH: "amd64",
			ReadFile: func(p string) ([]byte, error) {
				if p == "/etc/os-release" {
					return []byte("PRETTY_NAME=\"Ubuntu 24.04 LTS\"\nID=ubuntu\nID_LIKE=debian\n"), nil
				}
				return nil, os.ErrNotExist
			},
			Stat: func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
			LookPath: func(bin string) (string, error) {
				if bin == systemctlBin {
					return "/usr/bin/systemctl", nil
				}
				return "", exec.ErrNotFound
			},
			Geteuid:  func() int { return 1000 },
			Getenv:   func(string) string { return "tester" },
			Username: func() (string, error) { return "tester", nil },
			Now:      time.Now,
		},
	}
	ids := make([]string, 0, 15)
	for _, c := range checker.Run().Checks {
		ids = append(ids, c.ID)
	}
	return ids
}

// ---------- 2. 恶意 id：一律 404，且不产生任何执行 ----------

func TestUnknownIDsNeverExecute(t *testing.T) {
	hostile := []string{
		"",
		"../../etc/passwd",
		"install.node;rm -rf /",
		"$(whoami)",
		"`id`",
		"install.node ",
		"INSTALL.NODE",
		"install.node/run",
		"install.node\x00",
		"install.node\nrm -rf /",
		"set.token;curl evil.example",
		"--help",
		strings.Repeat("a", 4096),
	}
	h := newHarness(t)
	for _, id := range hostile {
		res, f := h.run(id)
		if f == nil {
			t.Fatalf("id=%q 竟然执行了：%+v", id, res)
		}
		if f.Status != 404 {
			t.Fatalf("id=%q 返回 %d，期望 404（%s）", id, f.Status, f.Message)
		}
	}
	if n := h.runner.count(); n != 0 {
		t.Fatalf("恶意 id 触发了 %d 次子进程调用", n)
	}
	// 配置文件也不能被碰（恶意 id 不可能走到规划与写盘）。
	if _, err := os.Stat(h.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("配置文件被创建了: %v", err)
	}
}

// ---------- 3. 权限：needsRoot 只允许回环 ----------

func TestNeedsRootOnlyFromLoopback(t *testing.T) {
	remoteCases := []Source{
		{Addr: "192.168.1.50:41234"},
		{Addr: "192.168.1.50:41234", Proxied: "X-Forwarded-For: 203.0.113.9"},
		{Addr: "127.0.0.1:41234", Proxied: "X-Real-IP: 203.0.113.9"},
		{Addr: ""},
	}
	for _, src := range remoteCases {
		h := newHarness(t)
		res, err := h.svc.Run(context.Background(), "install.curl", src)
		if err == nil {
			t.Fatalf("来源 %+v 竟然执行了：%+v", src, res)
		}
		var f *Failure
		if !errors.As(err, &f) {
			t.Fatalf("来源 %+v 的错误类型不对: %v", src, err)
		}
		if f.Status != 403 {
			t.Fatalf("来源 %+v 返回 %d，期望 403", src, f.Status)
		}
		if f.Detail == "" {
			t.Fatalf("403 必须在 detail 里说明原因")
		}
		if n := h.runner.count(); n != 0 {
			t.Fatalf("403 之后 runner 被调用了 %d 次", n)
		}
	}

	// 回环来源放行（本机 + root → 真的执行）。
	h := newHarness(t)
	res, f := h.run("install.curl")
	if f != nil {
		t.Fatalf("回环来源被拦了：%d %s", f.Status, f.Detail)
	}
	if !res.OK || res.Skipped || len(res.Steps) != 2 {
		t.Fatalf("回环来源应执行两步 apt，实际 %+v", res)
	}
	if n := h.runner.count(); n != 2 {
		t.Fatalf("runner 调用次数=%d，期望 2", n)
	}
}

// ---------- 4. 并发：第二个请求 409 ----------

func TestConcurrentRunGetsConflict(t *testing.T) {
	h := newHarness(t)
	gate := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	h.runner.fn = func(ctx context.Context, argv []string) (int, []byte, error) {
		once.Do(func() { close(started) })
		<-gate
		return 0, []byte("ok"), nil
	}

	done := make(chan Result, 1)
	go func() {
		res, err := h.svc.Run(context.Background(), "install.curl", h.local())
		if err != nil {
			done <- Result{Error: err.Error()}
			return
		}
		done <- res
	}()
	<-started

	if running := h.svc.Catalog().Running; running == nil || running.ID != "install.curl" {
		t.Fatalf("目录里的 running 必须是 install.curl，实际 %+v", running)
	}
	res, f := h.run("install.git")
	if f == nil {
		t.Fatalf("并发请求竟然执行了：%+v", res)
	}
	if f.Status != 409 {
		t.Fatalf("并发请求返回 %d，期望 409", f.Status)
	}
	if !strings.Contains(f.Detail, "install.curl") {
		t.Fatalf("409 的 detail 应说明是谁在跑：%q", f.Detail)
	}
	close(gate)
	if got := <-done; !got.OK {
		t.Fatalf("第一个请求应当成功：%+v", got)
	}
	if h.svc.Catalog().Running != nil {
		t.Fatal("跑完之后 running 必须回到 null")
	}
}

// ---------- 5. 超时 ----------

func TestStepTimeoutKillsAndReports(t *testing.T) {
	h := newHarness(t)
	h.svc.StepTimeout = 20 * time.Millisecond
	h.svc.TotalTimeout = 5 * time.Second
	h.runner.fn = func(ctx context.Context, argv []string) (int, []byte, error) {
		time.Sleep(150 * time.Millisecond) // 故意不理会 ctx：仍要被判成超时
		return 0, []byte("太晚了"), nil
	}
	res, f := h.run("install.curl")
	if f != nil {
		t.Fatalf("超时不该是「没能开始」：%d %s", f.Status, f.Detail)
	}
	if res.OK {
		t.Fatalf("超时必须 ok:false：%+v", res)
	}
	if len(res.Steps) != 1 {
		t.Fatalf("应在第一次超时就停下，实际步骤 %+v", res.Steps)
	}
	if !strings.Contains(res.Error, "被中止") {
		t.Fatalf("error 应说明超时：%q", res.Error)
	}
	if !strings.Contains(res.Steps[0].Output, "被中止") {
		t.Fatalf("这一步的 output 也要有说明：%q", res.Steps[0].Output)
	}
	if res.Verify != nil {
		t.Fatalf("失败时不该回填 verify：%+v", res.Verify)
	}
}

func TestTotalTimeoutLimitsWholeRun(t *testing.T) {
	h := newHarness(t)
	h.svc.StepTimeout = 5 * time.Second
	h.svc.TotalTimeout = 30 * time.Millisecond
	h.runner.fn = func(ctx context.Context, argv []string) (int, []byte, error) {
		time.Sleep(120 * time.Millisecond)
		return 0, nil, nil
	}
	res, f := h.run("install.curl")
	if f != nil {
		t.Fatalf("总超时不该是「没能开始」：%+v", f)
	}
	if res.OK {
		t.Fatal("总时长超过上限必须 ok:false")
	}
	if !strings.Contains(res.Error, "总预算") {
		t.Fatalf("error 应说明总预算用完：%q", res.Error)
	}
}

// ---------- 6. 输出上限 ----------

func TestOutputTruncatedToTail(t *testing.T) {
	h := newHarness(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), 64<<10) // 1 MiB
	big = append(big, []byte("TAIL-MARKER")...)
	h.runner.fn = func(ctx context.Context, argv []string) (int, []byte, error) {
		return 0, big, nil
	}
	res, f := h.run("install.curl")
	if f != nil {
		t.Fatalf("不该失败：%+v", f)
	}
	if !res.OK {
		t.Fatalf("应当成功：%+v", res)
	}
	step := res.Steps[0]
	if len(step.Output) > MaxOutputBytes {
		t.Fatalf("output 长度=%d，超过 %d", len(step.Output), MaxOutputBytes)
	}
	if !strings.HasSuffix(step.Output, "TAIL-MARKER") {
		t.Fatalf("必须保留尾部：%q", step.Output[len(step.Output)-32:])
	}
	if !step.Truncated {
		t.Fatal("截断时必须标记 truncated:true")
	}
}

func TestTailBufferKeepsTail(t *testing.T) {
	tb := newTailBuffer(8)
	for _, chunk := range []string{"aaaa", "bbbb", "cccc", "dddd"} {
		if _, err := tb.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if got := string(tb.Bytes()); got != "ccccdddd" {
		t.Fatalf("尾部=%q，期望 ccccdddd", got)
	}
	if !tb.Dropped {
		t.Fatal("丢弃过头部必须记下来")
	}
	// 一次写入就超过上限：只留这一块的后 limit 字节。
	if _, err := tb.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	if got := string(tb.Bytes()); got != "23456789" {
		t.Fatalf("单次超长写入的尾部=%q，期望 23456789", got)
	}
}

// ---------- 7. 幂等 ----------

func TestIdempotentSkipDoesNotExecute(t *testing.T) {
	h := newHarness(t)
	h.svc.Env.LookPath = func(bin string) (string, error) {
		if bin == "curl" {
			return "/usr/bin/curl", nil
		}
		return "", exec.ErrNotFound
	}
	res, f := h.run("install.curl")
	if f != nil {
		t.Fatalf("幂等跳过不该是失败：%d %s", f.Status, f.Detail)
	}
	if !res.OK || !res.Skipped {
		t.Fatalf("应当 ok:true 且 skipped:true：%+v", res)
	}
	if !strings.Contains(res.SkipReason, "/usr/bin/curl") {
		t.Fatalf("跳过原因应点明路径：%q", res.SkipReason)
	}
	if len(res.Steps) != 0 {
		t.Fatalf("跳过时不该有执行步骤：%+v", res.Steps)
	}
	if n := h.runner.count(); n != 0 {
		t.Fatalf("跳过时 runner 被调用了 %d 次", n)
	}
	if res.Verify == nil || res.Verify.CheckID != "curl" {
		t.Fatalf("跳过也该带上体检结论：%+v", res.Verify)
	}
	// 目录里也应当显示为不可用（已经是 ok / 已装好）。
	if v := h.view("install.curl"); v.Available {
		t.Fatalf("已装好的动作不该 available：%+v", v)
	}
}

// ---------- 8. 发行版分派 ----------

func TestDistroDispatch(t *testing.T) {
	cases := []struct {
		name string
		os   string
		want [][]string
	}{
		{
			"Debian", "ID=ubuntu\nID_LIKE=debian\n",
			[][]string{{"apt-get", "update"}, {"apt-get", "install", "-y", "nodejs", "npm"}},
		},
		{
			"Arch", "ID=omarchy\nID_LIKE=arch\n",
			[][]string{{"pacman", "-S", "--noconfirm", "nodejs", "npm"}},
		},
		{
			"Fedora", "ID=fedora\n",
			[][]string{{"dnf", "install", "-y", "nodejs", "npm"}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.svc.Env.ReadFile = func(p string) ([]byte, error) {
				if p == osReleasePath {
					return []byte(c.os), nil
				}
				return os.ReadFile(p)
			}
			v := h.view("install.node")
			if !v.Available {
				t.Fatalf("%s 上 install.node 应当可用：%+v", c.name, v)
			}
			res, f := h.run("install.node")
			if f != nil {
				t.Fatalf("不该失败：%+v", f)
			}
			if !res.OK || len(res.Steps) != len(c.want) {
				t.Fatalf("步骤数=%d，期望 %d：%+v", len(res.Steps), len(c.want), res.Steps)
			}
			for i, want := range c.want {
				got := res.Steps[i].Argv
				if strings.Join(got, " ") != strings.Join(want, " ") {
					t.Fatalf("第 %d 步 argv=%v，期望 %v", i, got, want)
				}
			}
		})
	}

	t.Run("未知发行版", func(t *testing.T) {
		h := newHarness(t)
		h.svc.Env.ReadFile = func(p string) ([]byte, error) {
			if p == osReleasePath {
				return []byte("ID=alpine\n"), nil
			}
			return os.ReadFile(p)
		}
		v := h.view("install.node")
		if v.Available {
			t.Fatalf("未知发行版必须 available:false：%+v", v)
		}
		// needsRoot 的动作会在后面追加「提权状态：…」，所以断言前缀。
		if !strings.HasPrefix(v.BlockedReason, "不认识的发行版，请手动安装") {
			t.Fatalf("blockedReason=%q", v.BlockedReason)
		}
		if _, f := h.run("install.node"); f == nil || f.Status != 409 {
			t.Fatalf("未知发行版直接 POST 应当 409，实际 %+v", f)
		}
		if n := h.runner.count(); n != 0 {
			t.Fatalf("未知发行版不能执行任何命令，实际 %d 次", n)
		}
	})

	t.Run("没有 os-release", func(t *testing.T) {
		h := newHarness(t)
		h.svc.Env.ReadFile = func(string) ([]byte, error) { return nil, os.ErrNotExist }
		if v := h.view("install.git"); v.Available || !strings.HasPrefix(v.BlockedReason, "不认识的发行版，请手动安装") {
			t.Fatalf("读不到 os-release 也算未知发行版：%+v", v)
		}
	})
}

func TestParseOSRelease(t *testing.T) {
	cases := []struct {
		raw  string
		want Family
	}{
		{"ID=ubuntu\nID_LIKE=debian\n", FamilyDebian},
		{"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\n", FamilyDebian},
		{"ID=omarchy\nID_LIKE=arch\n", FamilyArch},
		{"ID=arch\n", FamilyArch},
		{"ID=fedora\n", FamilyFedora},
		{"ID=centos\nID_LIKE=\"rhel fedora\"\n", FamilyFedora},
		{"ID=alpine\n", FamilyUnknown},
		{"", FamilyUnknown},
		{"# ID=ubuntu\n", FamilyUnknown},
	}
	for _, c := range cases {
		if got := ParseOSRelease([]byte(c.raw)).Family; got != c.want {
			t.Fatalf("os-release=%q 判定=%q，期望 %q", c.raw, got, c.want)
		}
	}
}

// argv 全是常量：任何一步都不包含调用方能影响的内容。
func TestArgvAreConstants(t *testing.T) {
	forbidden := []string{";", "|", "&", "$", "`", ">", "<", "\n"}
	valid := map[string]bool{
		"apt-get": true, "install": true, "-y": true, "update": true,
		"pacman": true, "-S": true, "--noconfirm": true,
		"dnf": true, "nodejs": true, "npm": true, "curl": true, "git": true,
		"systemctl": true, "daemon-reload": true, "enable": true, "--now": true, "ai-stationd.service": true,
	}
	for _, osRelease := range []string{"ID=debian\n", "ID=arch\n", "ID=fedora\n"} {
		h := newHarness(t)
		h.svc.Env.ReadFile = func(p string) ([]byte, error) {
			if p == osReleasePath {
				return []byte(osRelease), nil
			}
			return os.ReadFile(p)
		}
		env := h.svc.env()
		for _, sp := range Specs() {
			for _, st := range sp.Plan(env).Steps {
				for _, tok := range st.Argv {
					if !valid[tok] {
						t.Fatalf("%s 的 argv 里出现了非白名单常量 %q（argv=%v）", sp.ID, tok, st.Argv)
					}
					for _, bad := range forbidden {
						if strings.Contains(tok, bad) {
							t.Fatalf("%s 的 argv 含 shell 元字符 %q：%v", sp.ID, bad, st.Argv)
						}
					}
				}
				if len(st.Argv) == 0 && st.Apply == nil {
					t.Fatalf("%s 有既没有 argv 也没有 Apply 的空步骤", sp.ID)
				}
			}
		}
	}
}

// ---------- 9. set.token ----------

func TestSetTokenWritesConfig(t *testing.T) {
	h := newHarness(t)
	// 已有配置是 0644：其它字段必须原样保留，但**权限位必须被强制降到 0600**
	// （里面马上要放 token；沿用旧权限位等于让同机其它用户读到）。
	original := `{
  "addr": "127.0.0.1:7777",
  "servicesPath": "/data/infra/services.json",
  "wgInterface": "wg0",
  "wgPeerNames": {"abc": "ipad"},
  "token": ""
}
`
	if err := os.WriteFile(h.cfgPath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	res, f := h.run("set.token")
	if f != nil {
		t.Fatalf("不该失败：%d %s", f.Status, f.Detail)
	}
	if !res.OK || res.Skipped {
		t.Fatalf("应当真的执行了：%+v", res)
	}
	if len(res.Steps) != 1 || len(res.Steps[0].Argv) != 0 {
		t.Fatalf("写配置这一步不该有 argv（不是子进程）：%+v", res.Steps)
	}
	if n := h.runner.count(); n != 0 {
		t.Fatalf("set.token 不该产生任何子进程，实际 %d 次", n)
	}

	fi, err := os.Stat(h.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("原文件 644，写 token 后权限=%o，期望强制 600", perm)
	}
	raw, err := os.ReadFile(h.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("写出来的不是合法 JSON: %v", err)
	}
	token, _ := got["token"].(string)
	if len(token) != 64 {
		t.Fatalf("token 长度=%d，期望 64（32 字节十六进制）", len(token))
	}
	if got["servicesPath"] != "/data/infra/services.json" || got["wgInterface"] != "wg0" {
		t.Fatalf("其它字段被改动了：%+v", got)
	}
	if _, ok := got["wgPeerNames"]; !ok {
		t.Fatalf("wgPeerNames 丢了：%+v", got)
	}

	// 明文 token 只出现在响应顶层的 secret 里，且只有一次。
	if res.Secret != token {
		t.Fatalf("响应 secret 应与写入文件的 token 一致（长度 %d vs %d）", len(res.Secret), len(token))
	}
	if strings.Contains(res.Steps[0].Output, token) {
		t.Fatal("步骤输出里泄漏了 token")
	}
	if res.Verify != nil && strings.Contains(res.Verify.Detail, token) {
		t.Fatal("verify 里泄漏了 token")
	}
	if !strings.Contains(res.Steps[0].Output, "600") {
		t.Fatalf("输出应说明权限：%q", res.Steps[0].Output)
	}
	if res.Verify == nil || res.Verify.CheckID != "token" {
		t.Fatalf("执行后必须回填体检：%+v", res.Verify)
	}
	if !strings.Contains(res.Verify.Detail, "重启") {
		t.Fatalf("verify 应提示重启后生效：%q", res.Verify.Detail)
	}
	// requiresRestart 面向调用方。
	if v := h.view("set.token"); !v.RequiresRestart {
		t.Fatalf("set.token 必须 requiresRestart:true：%+v", v)
	}

	// 审计日志：五列、不含 token、不含命令输出。
	logRaw, err := os.ReadFile(h.svc.LogPath)
	if err != nil {
		t.Fatalf("审计日志没写出来: %v", err)
	}
	line := strings.TrimSpace(string(logRaw))
	fields := strings.Split(line, "\t")
	if len(fields) != 5 {
		t.Fatalf("审计行应有五列，实际 %d：%q", len(fields), line)
	}
	if fields[1] != "set.token" || fields[3] != "true" {
		t.Fatalf("审计列不对：%q", line)
	}
	if strings.Contains(line, token) {
		t.Fatal("审计日志里出现了 token")
	}
	if strings.Contains(line, "已写入") {
		t.Fatal("审计日志里不该有命令/步骤输出")
	}
	if fi, err := os.Stat(h.svc.LogPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("actions.log 权限应为 600: %v %v", err, fi.Mode().Perm())
	}

	// 再跑一次：token 已经存在 → 跳过。
	if again, f := h.run("set.token"); f != nil || !again.Skipped {
		t.Fatalf("第二次应当幂等跳过：%+v / %+v", again, f)
	}
}

func TestSetTokenBlockedWhenEnvTokenSet(t *testing.T) {
	h := newHarness(t)
	h.svc.Env.Getenv = func(k string) string {
		if k == "AI_STATION_TOKEN" {
			return "from-env"
		}
		return ""
	}
	v := h.view("set.token")
	if v.Available {
		t.Fatalf("token 来自环境变量时不该可用：%+v", v)
	}
	if !strings.Contains(v.BlockedReason, "AI_STATION_TOKEN") {
		t.Fatalf("blockedReason 应点明环境变量：%q", v.BlockedReason)
	}
	if _, f := h.run("set.token"); f == nil || f.Status != 409 {
		t.Fatalf("应当 409，实际 %+v", f)
	}
	if _, err := os.Stat(h.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("被挡住时不该碰配置文件")
	}
}

func TestSetListenLoopback(t *testing.T) {
	h := newHarness(t)
	if err := os.WriteFile(h.cfgPath, []byte("{\n  \"addr\": \"0.0.0.0:8080\",\n  \"wgInterface\": \"wg0\"\n}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	h.setCfg(func(c *settings.Config) { c.Addr = "0.0.0.0:8080" })
	res, f := h.run("set.listen-loopback")
	if f != nil {
		t.Fatalf("不该失败：%d %s", f.Status, f.Detail)
	}
	if !res.OK {
		t.Fatalf("应当成功：%+v", res)
	}
	raw, err := os.ReadFile(h.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["addr"] != "127.0.0.1:8080" {
		t.Fatalf("addr=%v，期望保留端口 8080", got["addr"])
	}
	if got["wgInterface"] != "wg0" {
		t.Fatalf("其它字段被改了：%+v", got)
	}
	if fi, _ := os.Stat(h.cfgPath); fi.Mode().Perm() != 0o640 {
		t.Fatalf("权限位应保留 640，实际 %o", fi.Mode().Perm())
	}

	// 已经是回环 → 跳过。
	h2 := newHarness(t)
	if err := os.WriteFile(h2.cfgPath, []byte("{\"addr\":\"127.0.0.1:7777\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	again, f := h2.run("set.listen-loopback")
	if f != nil || !again.Skipped {
		t.Fatalf("已是回环地址应当跳过：%+v / %+v", again, f)
	}
}

// ---------- 10. enable.autostart ----------

func TestEnableAutostart(t *testing.T) {
	t.Run("没有 systemd", func(t *testing.T) {
		h := newHarness(t)
		h.svc.Env.Stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
		v := h.view("enable.autostart")
		if v.Available {
			t.Fatalf("没有 systemd 必须 available:false：%+v", v)
		}
		if !strings.Contains(v.BlockedReason, "systemd") {
			t.Fatalf("blockedReason=%q", v.BlockedReason)
		}
	})

	t.Run("不是 root", func(t *testing.T) {
		h := newHarness(t)
		h.svc.Env.Geteuid = func() int { return 1000 }
		v := h.view("enable.autostart")
		if v.Available || !strings.Contains(v.BlockedReason, "root") {
			t.Fatalf("非 root 必须挡住并说明权限：%+v", v)
		}
	})

	t.Run("已经 enabled 且 active", func(t *testing.T) {
		h := newHarness(t) // runner 对 is-enabled / is-active 都返回 0
		res, f := h.run("enable.autostart")
		if f != nil {
			t.Fatalf("不该失败：%+v", f)
		}
		if !res.Skipped {
			t.Fatalf("已经注册过应当跳过：%+v", res)
		}
		if n := h.runner.count(); n != 2 {
			t.Fatalf("跳过判定只该跑两条只读查询，实际 %d 次", n)
		}
	})
}

// autostartPrecheck 返回非 0 时不算跳过：走正常三步。
func TestEnableAutostartRunsThreeSteps(t *testing.T) {
	h := newHarness(t)
	h.runner.fn = func(ctx context.Context, argv []string) (int, []byte, error) {
		if len(argv) > 1 && argv[1] == "is-enabled" {
			return 1, []byte("disabled"), nil
		}
		return 0, []byte("ok"), nil
	}
	res, f := h.run("enable.autostart")
	if f != nil {
		t.Fatalf("不该失败：%+v", f)
	}
	if res.Skipped || !res.OK {
		t.Fatalf("应当真的执行：%+v", res)
	}
	if len(res.Steps) != 3 {
		t.Fatalf("步骤数=%d，期望 3（写单元 + daemon-reload + enable --now）：%+v", len(res.Steps), res.Steps)
	}
	want := [][]string{
		{},
		{"systemctl", "daemon-reload"},
		{"systemctl", "enable", "--now", "ai-stationd.service"},
	}
	for i, w := range want {
		if strings.Join(res.Steps[i].Argv, " ") != strings.Join(w, " ") {
			t.Fatalf("第 %d 步 argv=%v，期望 %v", i, res.Steps[i].Argv, w)
		}
	}
	unit, err := os.ReadFile(h.svc.Env.UnitPath)
	if err != nil {
		t.Fatalf("单元文件没写出来: %v", err)
	}
	text := string(unit)
	if !strings.Contains(text, "User=tester") || !strings.Contains(text, "XDG_RUNTIME_DIR=/run/user/1000") {
		t.Fatalf("单元文件没按当前用户填好：%s", text)
	}
	// Group 取主组名，不是用户名（主组名 ≠ 用户名的机器上，Group=<用户名> 会让服务起不来）。
	if !strings.Contains(text, "Group=tester") {
		t.Fatalf("Group 应填主组名：%s", text)
	}
	// ExecStart 用二进制的真实路径，不硬编码 /usr/local/bin/ai-stationd。
	if !strings.Contains(text, "ExecStart=/opt/ai-stationd/ai-stationd") {
		t.Fatalf("ExecStart 应填真实路径：%s", text)
	}
	if strings.Contains(text, "ExecStart=/usr/local/bin/ai-stationd") {
		t.Fatalf("ExecStart 还是模板里的硬编码路径：%s", text)
	}
	if strings.Contains(text, unitUserPlaceholder) || strings.Contains(text, unitUIDPlaceholder) {
		t.Fatalf("单元文件里还有未替换的占位符：%s", text)
	}
	if !strings.Contains(text, "Environment=HOME=/home/tester") {
		t.Fatalf("HOME 没填成真实家目录：%s", text)
	}
	// 写单元这一步没有 argv（不是子进程）。
	if len(res.Steps[0].Argv) != 0 {
		t.Fatalf("写单元文件不该有 argv：%v", res.Steps[0].Argv)
	}
}

// 内置模板必须与 packaging/ai-stationd.service 一致（go:embed 不能跨模块目录，只能比对）。
func TestUnitTemplateMatchesPackaging(t *testing.T) {
	repoCopy := filepath.Join("..", "..", "..", "packaging", "ai-stationd.service")
	want, err := os.ReadFile(repoCopy)
	if err != nil {
		t.Skipf("读不到 %s，跳过（脱离仓库运行 go test 时会这样）: %v", repoCopy, err)
	}
	if !bytes.Equal(UnitTemplate(), want) {
		t.Fatalf("内置单元模板与 %s 不一致：改了 packaging 记得同步 daemon/internal/actions/assets/", repoCopy)
	}
}

// ---------- 11. 追加：单元文件绝不静默覆盖 ----------

func TestEnableAutostartRefusesToOverwrite(t *testing.T) {
	h := newHarness(t)
	mine := "[Unit]\nDescription=我自己写的\n\n[Service]\nUser=alice\nExecStart=/opt/custom/ai-stationd --port 9999\n\n[Install]\nWantedBy=multi-user.target\n"
	if err := os.WriteFile(h.svc.Env.UnitPath, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}

	v := h.view("enable.autostart")
	if v.Available {
		t.Fatalf("既有单元内容不同时必须 available:false：%+v", v)
	}
	if !strings.Contains(v.BlockedReason, "内容与本次模板不同") {
		t.Fatalf("blockedReason 应说明没有覆盖：%q", v.BlockedReason)
	}
	if !strings.Contains(v.BlockedReason, "差异摘要") || !strings.Contains(v.BlockedReason, "User=alice") {
		t.Fatalf("blockedReason 应给出差异摘要：%q", v.BlockedReason)
	}

	if _, f := h.run("enable.autostart"); f == nil || f.Status != 409 {
		t.Fatalf("冲突时 POST 应 409，实际 %+v", f)
	}
	after, err := os.ReadFile(h.svc.Env.UnitPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != mine {
		t.Fatalf("既有单元被改动了：%s", after)
	}
	if n := h.runner.count(); n != 0 {
		t.Fatalf("冲突时不该跑任何子进程，实际 %d 次", n)
	}
}

func TestEnableAutostartKeepsIdenticalUnitAndMode(t *testing.T) {
	h := newHarness(t)
	spec, err := buildUnit(h.svc.env())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.svc.Env.UnitPath, spec.content, 0o600); err != nil {
		t.Fatal(err)
	}
	h.runner.fn = func(ctx context.Context, argv []string) (int, []byte, error) {
		if len(argv) > 1 && argv[1] == "is-enabled" {
			return 1, nil, nil // 没 enable 过：走正常三步
		}
		return 0, nil, nil
	}
	res, f := h.run("enable.autostart")
	if f != nil || !res.OK {
		t.Fatalf("内容一致时不该失败：%+v / %+v", res, f)
	}
	fi, err := os.Stat(h.svc.Env.UnitPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("内容一致时权限位应保留 600，实际 %o", perm)
	}
	after, _ := os.ReadFile(h.svc.Env.UnitPath)
	if !bytes.Equal(after, spec.content) {
		t.Fatal("内容一致时不该改写单元文件")
	}
}

// ---------- 12. 追加：set.listen-loopback 只允许本机 ----------

func TestSetListenLoopbackRejectsRemote(t *testing.T) {
	h := newHarness(t)
	if err := os.WriteFile(h.cfgPath, []byte("{\"addr\":\"0.0.0.0:8080\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.setCfg(func(c *settings.Config) { c.Addr = "0.0.0.0:8080" })

	// 远程 + 有 token 也不行：它会把远程客户端自己锁在门外。
	res, err := h.svc.Run(context.Background(), "set.listen-loopback", Source{Addr: "192.168.1.50:41234"})
	if err == nil {
		t.Fatalf("远程触发竟然执行了：%+v", res)
	}
	var f *Failure
	if !errors.As(err, &f) || f.Status != 403 {
		t.Fatalf("远程触发应 403，实际 %v", err)
	}
	if !strings.Contains(f.Detail, "锁在门外") {
		t.Fatalf("detail 应解释自锁风险：%q", f.Detail)
	}
	raw, _ := os.ReadFile(h.cfgPath)
	if !strings.Contains(string(raw), "0.0.0.0:8080") {
		t.Fatalf("被挡住时不该改配置：%s", raw)
	}
}

// ---------- 13. 追加：预算关系与进程组 ----------

func TestBudgetInvariants(t *testing.T) {
	if MaxTotalDuration <= 2*MaxStepDuration {
		t.Fatalf("总预算 %v 必须大于两步之和 %v（否则第二步必然被总时长掐断）",
			MaxTotalDuration, 2*MaxStepDuration)
	}
	if MaxStepDuration <= KillGrace {
		t.Fatalf("单步预算 %v 必须明显大于宽限期 %v", MaxStepDuration, KillGrace)
	}
	if MaxOutputBytes != 8<<10 {
		t.Fatalf("每步输出上限必须是 8 KiB，实际 %d", MaxOutputBytes)
	}
}

// 超时必须杀掉整个进程组：只杀父进程会留下持锁的孤儿 dpkg。
//
// 用「忽略 SIGTERM 的中间 shell + 后台 sleep」模拟 apt-get → dpkg：
// 只看父进程死没死是不够的，必须确认整组都没了。
func TestExecRunnerKillsWholeProcessGroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只在 Linux 上用 /proc 判定进程存活")
	}
	grace := 300 * time.Millisecond
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	// 中间那层 sh 忽略 SIGTERM，只有整组 SIGKILL 才能收掉它。
	argv := []string{"/bin/sh", "-c", `sh -c 'trap "" TERM; sleep 30' & echo $! > ` + pidFile + `; wait`}
	if _, _, err := ExecRunnerWithGrace(grace)(ctx, argv); err != nil {
		t.Fatalf("ExecRunner 返回错误: %v", err)
	}
	pid := waitForPid(t, pidFile)
	if pid == 0 {
		t.Skip("拿不到孙进程 pid（环境里没有 /bin/sh 或 sleep），跳过")
	}
	if !waitProcessGone(pid, grace+3*time.Second) {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill() // 别把探针留在用户机器上
		}
		t.Fatalf("超时后孙进程 %d 仍存活：只杀了父进程，会留下持锁的孤儿", pid)
	}
}

// 直接验第一段：终止必须发到**整个进程组**，不是只发给父进程。
// 宽限期给 2 秒而断言 500ms 内消失 —— 那就只能是 SIGTERM 到位，不是靠宽限期后的 SIGKILL。
func TestTerminateProcessGroupSendsSIGTERMToGroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只在 Linux 上用 /proc 判定进程存活")
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	cmd := exec.Command("/bin/sh", "-c", "sleep 30 & echo $! > "+pidFile+"; wait")
	setProcessGroup(cmd)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Skipf("起不了 /bin/sh：%v", err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	pid := waitForPid(t, pidFile)
	if pid == 0 {
		t.Skip("拿不到孙进程 pid，跳过")
	}
	if err := terminateProcessGroup(cmd, 2*time.Second); err != nil {
		t.Fatalf("terminateProcessGroup: %v", err)
	}
	if !waitProcessGone(pid, 500*time.Millisecond) {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
		t.Fatal("SIGTERM 没有发到整个进程组：孙进程在宽限期内仍然存活")
	}
}

// waitForPid 等 cmd 把子进程 pid 写进文件（最多 1 秒）。
func waitForPid(t *testing.T, path string) int {
	t.Helper()
	for i := 0; i < 100; i++ {
		if b, err := os.ReadFile(path); err == nil {
			if n, convErr := strconv.Atoi(strings.TrimSpace(string(b))); convErr == nil && n > 0 {
				return n
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return 0
}

func waitProcessGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if _, err := os.Stat("/proc/" + strconv.Itoa(pid)); errors.Is(err, os.ErrNotExist) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// ---------- 14. 提权通道：sudoers 片段 ----------

func TestSudoRuleContentIsPrecise(t *testing.T) {
	h := newHarness(t)
	h.svc.Env.LookPath = debianBins()
	rule, err := RenderSudoRule(h.svc.env())
	if err != nil {
		t.Fatal(err)
	}
	if rule.Path != SudoersPath || rule.Mode != "0440" {
		t.Fatalf("path=%q mode=%q", rule.Path, rule.Mode)
	}
	if strings.Contains(rule.Content, "ALL") {
		t.Fatalf("规则里出现了 ALL（不允许）：\n%s", rule.Content)
	}
	if strings.Contains(rule.Content, "*") {
		t.Fatalf("规则里出现了通配 *（不允许）：\n%s", rule.Content)
	}
	if !strings.Contains(rule.Content, "Cmnd_Alias "+SudoAlias+" = ") {
		t.Fatalf("缺少 Cmnd_Alias 定义：\n%s", rule.Content)
	}
	if !strings.Contains(rule.Content, "tester") {
		t.Fatalf("缺少 daemon 用户：\n%s", rule.Content)
	}
	if !strings.HasPrefix(rule.Content, "# 由 ai-stationd 生成") {
		t.Fatalf("缺少来源说明：\n%s", rule.Content)
	}
	wantCmds := []string{
		"/usr/bin/apt-get update",
		"/usr/bin/apt-get install -y curl",
		"/usr/bin/apt-get install -y nodejs npm",
		"/usr/bin/apt-get install -y git",
		"/usr/bin/systemctl daemon-reload",
		"/usr/bin/systemctl enable --now ai-stationd.service",
	}
	if strings.Join(rule.Commands, " | ") != strings.Join(wantCmds, " | ") {
		t.Fatalf("命令清单=%v，期望 %v", rule.Commands, wantCmds)
	}
	for _, cmd := range rule.Commands {
		if !strings.HasPrefix(cmd, "/") {
			t.Fatalf("命令不是绝对路径：%q", cmd)
		}
		if !strings.Contains(rule.Content, cmd) {
			t.Fatalf("规则内容里缺少命令 %q", cmd)
		}
	}
	// sha256 必须和内容对得上（事后核对文件就靠它）。
	sum := sha256.Sum256([]byte(rule.Content))
	if hex.EncodeToString(sum[:]) != rule.SHA256 {
		t.Fatalf("sha256=%s 与内容不符", rule.SHA256)
	}
	// 安装命令必须**单行**且不用 heredoc：内容里的换行/引号一旦没处理对，
	// 用户复制粘贴就会执行注入行（复审实测过 heredoc 被打断）。
	if strings.Contains(rule.InstallCommand, "\n") {
		t.Fatalf("installCommand 必须是单行：%q", rule.InstallCommand)
	}
	if strings.Contains(rule.InstallCommand, "EOF") {
		t.Fatalf("installCommand 不该再用 heredoc：%q", rule.InstallCommand)
	}
	if !strings.HasPrefix(rule.InstallCommand, "printf '%s\\n' ") ||
		!strings.Contains(rule.InstallCommand, "| sudo tee "+SudoersPath+" >/dev/null") ||
		!strings.Contains(rule.InstallCommand, "sudo chmod 0440 "+SudoersPath) {
		t.Fatalf("installCommand 形状不对：%q", rule.InstallCommand)
	}
	// 每一行内容都作为独立的单引号参数出现。
	for _, line := range strings.Split(strings.TrimSuffix(rule.Content, "\n"), "\n") {
		if !strings.Contains(rule.InstallCommand, "'"+line+"'") {
			t.Fatalf("installCommand 里缺内容行：%q", line)
		}
	}
	if rule.RevertCommand != "sudo rm -f "+SudoersPath {
		t.Fatalf("revertCommand=%q", rule.RevertCommand)
	}
	// 主机字段写本机主机名，不是 ALL。
	host, _ := os.Hostname()
	if host != "" && !strings.Contains(rule.Content, host) {
		t.Fatalf("规则里应绑定本机主机名 %q：\n%s", host, rule.Content)
	}
}

func TestSudoRuleOmitsUnresolvableCommands(t *testing.T) {
	// 认不出发行版：三条装包命令不进规则，systemctl 的两条仍在，并给出说明。
	h := newHarness(t)
	h.svc.Env.ReadFile = func(p string) ([]byte, error) {
		if p == osReleasePath {
			return []byte("ID=alpine\n"), nil
		}
		return os.ReadFile(p)
	}
	rule, err := RenderSudoRule(h.svc.env())
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range rule.Commands {
		if strings.Contains(cmd, "apt-get") || strings.Contains(cmd, "pacman") || strings.Contains(cmd, "dnf") {
			t.Fatalf("认不出发行版时不该有装包命令：%v", rule.Commands)
		}
	}
	if len(rule.Commands) != 2 {
		t.Fatalf("应只剩 systemctl 的两条命令：%v", rule.Commands)
	}
	if len(rule.Omitted) == 0 || !strings.Contains(strings.Join(rule.Omitted, "；"), "认不出发行版") {
		t.Fatalf("omitted 应说明原因：%v", rule.Omitted)
	}

	// 一条都解析不到 → 不生成空规则。
	h2 := newHarness(t)
	h2.svc.Env.ReadFile = func(string) ([]byte, error) { return nil, os.ErrNotExist }
	h2.svc.Env.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	if _, err := RenderSudoRule(h2.svc.env()); err == nil {
		t.Fatal("一条命令都解析不到时必须报错，不生成空规则")
	}
	v := h2.view("enable.privileged")
	if v.Available {
		t.Fatalf("生成不出规则时不该 available：%+v", v)
	}
}

func TestEnablePrivilegedReturnsPrepared(t *testing.T) {
	h := newHarness(t)
	h.svc.Env.LookPath = debianBins()
	res, f := h.run("enable.privileged")
	if f != nil {
		t.Fatalf("不该失败：%+v", f)
	}
	if !res.OK || res.Skipped {
		t.Fatalf("应当生成成功：%+v", res)
	}
	if res.Prepared == nil {
		t.Fatal("响应里必须有 prepared")
	}
	p := res.Prepared
	if p.Path != SudoersPath || p.Mode != "0440" || p.Content == "" || p.InstallCommand == "" || p.RevertCommand == "" {
		t.Fatalf("prepared 字段不全：%+v", p)
	}
	// 只生成内容：步骤输出里不能声称"已安装"，也不能写盘。
	out := res.Steps[0].Output
	if !strings.Contains(out, "没有写盘") || !strings.Contains(out, "allow") && false {
		_ = out
	}
	if !strings.Contains(out, "没有写盘") {
		t.Fatalf("步骤输出应说明没有写盘：%q", out)
	}
	for _, cmd := range []string{"apt-get update", SudoAlias} {
		if !strings.Contains(out, cmd) && !strings.Contains(p.Content, cmd) {
			t.Fatalf("输出或内容里应包含 %q", cmd)
		}
	}
	if len(res.Steps[0].Argv) != 0 {
		t.Fatalf("生成规则不该有 argv（不是子进程）：%v", res.Steps[0].Argv)
	}
	// 幂等：体检说规则已装且一致 → 跳过。
	h2 := newHarness(t)
	h2.svc.Env.LookPath = debianBins()
	h2.svc.Env.Geteuid = func() int { return 1000 }
	h2.verifier.checks["sudo-rule"] = CheckSnapshot{ID: "sudo-rule", Title: "提权规则", Status: "ok",
		Code: "installed", Detail: "已装且一致"}
	again, f := h2.run("enable.privileged")
	if f != nil || !again.Skipped {
		t.Fatalf("规则已装且一致时应跳过：%+v / %+v", again, f)
	}
}

// ---------- 15. 提权通道：执行路径 ----------

func TestSudoPrefixOnRootActions(t *testing.T) {
	h := newHarness(t)
	h.svc.Env.Geteuid = func() int { return 1000 }
	h.svc.Env.LookPath = func(bin string) (string, error) {
		switch bin {
		case "sudo":
			return "/usr/bin/sudo", nil
		case "apt-get":
			return "/usr/bin/apt-get", nil
		case systemctlBin:
			return "/usr/bin/systemctl", nil
		}
		return "", exec.ErrNotFound
	}
	res, f := h.run("install.curl")
	if f != nil {
		t.Fatalf("不该失败：%+v", f)
	}
	if len(res.Steps) != 2 {
		t.Fatalf("步骤数=%d：%+v", len(res.Steps), res.Steps)
	}
	want := [][]string{
		{"sudo", "-n", "--", "apt-get", "update"},
		{"sudo", "-n", "--", "apt-get", "install", "-y", "curl"},
	}
	for i, w := range want {
		if strings.Join(res.Steps[i].Argv, " ") != strings.Join(w, " ") {
			t.Fatalf("第 %d 步 argv=%v，期望 %v", i, res.Steps[i].Argv, w)
		}
	}

	// enable.autostart：单元文件已存在且一致时才走 sudo（写文件不在授权里）。
	h2 := newHarness(t)
	h2.svc.Env.Geteuid = func() int { return 1000 }
	h2.svc.Env.LookPath = func(bin string) (string, error) {
		switch bin {
		case "sudo":
			return "/usr/bin/sudo", nil
		case systemctlBin:
			return "/usr/bin/systemctl", nil
		}
		return "", exec.ErrNotFound
	}
	spec, err := buildUnit(h2.svc.env())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h2.svc.Env.UnitPath, spec.content, 0o644); err != nil {
		t.Fatal(err)
	}
	h2.runner.fn = func(ctx context.Context, argv []string) (int, []byte, error) {
		for _, a := range argv {
			if a == "is-enabled" {
				return 1, nil, nil // 没 enable 过 → 走正常步骤
			}
		}
		return 0, nil, nil
	}
	res2, f2 := h2.run("enable.autostart")
	if f2 != nil {
		t.Fatalf("不该失败：%+v", f2)
	}
	if !res2.OK || res2.Skipped {
		t.Fatalf("应当执行：%+v", res2)
	}
	if strings.Join(res2.Steps[0].Argv, " ") != "sudo -n -- systemctl daemon-reload" {
		t.Fatalf("autostart 第一步应是 sudo 的 daemon-reload：%v", res2.Steps[0].Argv)
	}

	// 单元文件不存在 → 不写盘、也不假装能写（提权规则只授权 systemctl）。
	h3 := newHarness(t)
	h3.svc.Env.Geteuid = func() int { return 1000 }
	h3.svc.Env.LookPath = debianBins()
	if v := h3.view("enable.autostart"); v.Available || !strings.Contains(v.BlockedReason, "单元文件") {
		t.Fatalf("单元文件缺失时应挡住并说明：%+v", v)
	}
}

func TestSudoFailureIsActionable(t *testing.T) {
	h := newHarness(t)
	h.svc.Env.Geteuid = func() int { return 1000 }
	h.svc.Env.LookPath = func(bin string) (string, error) {
		switch bin {
		case "sudo":
			return "/usr/bin/sudo", nil
		case "apt-get":
			return "/usr/bin/apt-get", nil
		}
		return "", exec.ErrNotFound
	}
	const stderr = "sudo: a password is required\n"
	h.runner.fn = func(ctx context.Context, argv []string) (int, []byte, error) {
		return 1, []byte(stderr), nil
	}
	res, f := h.run("install.curl")
	if f != nil {
		t.Fatalf("sudo 失败是执行过的事实（200 + ok:false），不该是「没能开始」：%+v", f)
	}
	if res.OK {
		t.Fatal("sudo 失败必须 ok:false")
	}
	if !strings.Contains(res.Steps[0].Output, "a password is required") {
		t.Fatalf("原始 stderr 必须留在 output 里：%q", res.Steps[0].Output)
	}
	if !strings.Contains(res.Error, "enable.privileged") {
		t.Fatalf("error 应指向 enable.privileged：%q", res.Error)
	}
}

func TestPrivilegeThreeStates(t *testing.T) {
	// 1) 进程本身是 root
	h := newHarness(t) // 默认 Geteuid=0
	if v := h.view("install.curl"); v.Privilege == nil || v.Privilege.Mode != PrivilegeRoot {
		t.Fatalf("root 进程应为 mode=root：%+v", v.Privilege)
	}

	// 2) 提权规则已装（非 root）
	h2 := newHarness(t)
	h2.svc.Env.LookPath = sudoBins()
	h2.svc.Env.Geteuid = func() int { return 1000 }
	v := h2.view("install.curl")
	if v.Privilege == nil || v.Privilege.Mode != PrivilegeInstalled {
		t.Fatalf("规则已装应为 mode=rule：%+v", v.Privilege)
	}
	if !v.Available {
		t.Fatalf("规则已装 + 体检缺失时应当 available：%+v", v)
	}

	// 3) 没有规则
	h3 := newHarness(t)
	h3.svc.Env.LookPath = sudoBins()
	h3.svc.Env.Geteuid = func() int { return 1000 }
	h3.verifier.checks["sudo-rule"] = CheckSnapshot{ID: "sudo-rule", Title: "提权规则", Status: "skip",
		Code: "missing", Detail: "没有提权规则：sudo -n 仍然需要密码"}
	v3 := h3.view("install.curl")
	if v3.Available || v3.Privilege == nil || v3.Privilege.Mode != PrivilegeMissing {
		t.Fatalf("没有规则时应 available:false + mode=none：%+v", v3)
	}
	if !strings.Contains(v3.BlockedReason, "enable.privileged") {
		t.Fatalf("blockedReason 应指向 enable.privileged：%q", v3.BlockedReason)
	}
	// 三个状态都必须能在目录里区分出来。
	if h.view("install.curl").Privilege.Mode == v3.Privilege.Mode {
		t.Fatal("root 与 none 必须能区分")
	}
}

// ---------- 16. 回归：没有任何「自己提权」的路径 ----------

func TestNoSelfEscalationInSource(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	writeCalls := []string{"WriteAtomically", "os.WriteFile", "os.OpenFile", "os.Create", "os.MkdirAll", "os.Remove"}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, bad := range []string{"Setuid", "setuid", "syscall.Setgid", "Setgroups"} {
			if strings.Contains(src, bad) {
				t.Fatalf("%s 里出现了 %q：daemon 不许自己提权", name, bad)
			}
		}
		for _, line := range strings.Split(src, "\n") {
			if !strings.Contains(line, "SudoersPath") {
				continue
			}
			for _, call := range writeCalls {
				if strings.Contains(line, call) {
					t.Fatalf("%s 里有一行既提到 SudoersPath 又调用写盘函数：%s", name, strings.TrimSpace(line))
				}
			}
		}
	}
	// 整个包里只有 root 动作会走 "sudo -n --"，前缀是编译期常量。
	if strings.Join(sudoPrefix, " ") != "sudo -n --" {
		t.Fatalf("提权前缀必须固定为 sudo -n --，实际 %v", sudoPrefix)
	}
}

// 回归：没有 sudoers 时，需要 root 的动作不会「悄悄不用 sudo 直接跑」。
func TestRootActionsNeverRunWithoutPrefix(t *testing.T) {
	h := newHarness(t)
	h.svc.Env.Geteuid = func() int { return 1000 }
	h.svc.Env.LookPath = func(bin string) (string, error) {
		if bin == "sudo" {
			return "/usr/bin/sudo", nil
		}
		return "", exec.ErrNotFound
	}
	if _, f := h.run("install.git"); f != nil {
		t.Fatalf("不该失败：%+v", f)
	}
	for _, call := range h.runner.called() {
		if len(call) == 0 || call[0] != "sudo" {
			t.Fatalf("非 root 执行必须走 sudo 前缀，实际 %v", call)
		}
	}
}

// ---------- 17. 规则路径可信性（root 所有、非 root 不可写） ----------

// statEnv 用一张表构造「目录/文件的 uid 与权限」，测试不依赖宿主机真实布局。
type statEnv map[string]rootInfo

// trustStat 是给所有权校验用的 Stat 替身：表里有的按表返回，
// 标准系统目录按「root 所有的 0755 目录」返回，其它一律当 root 所有的 0755 可执行文件。
func trustStat(m statEnv) func(string) (os.FileInfo, error) {
	return func(p string) (os.FileInfo, error) {
		if fi, ok := m[p]; ok {
			return fi, nil
		}
		switch p {
		case "/", "/usr", "/usr/local", "/usr/bin", "/usr/local/bin", "/opt", "/home", systemdRunDirPath:
			return rootInfo{dir: true, mode: os.ModeDir | 0o755, uid: 0}, nil
		}
		return rootInfo{mode: 0o755, uid: 0}, nil
	}
}

func TestSudoRuleRejectsUntrustedPaths(t *testing.T) {
	rootDir := rootInfo{dir: true, mode: os.ModeDir | 0o755, uid: 0}
	rootFile := rootInfo{mode: 0o755, uid: 0}

	cases := []struct {
		name     string
		lookPath string
		stat     statEnv
		resolve  string // EvalSymlinks 的结果（空 = 恒等）
		wantIn   bool
		wantOmit string
	}{
		{
			name: "root 所有的系统路径 → 进规则", lookPath: "/usr/bin/apt-get",
			stat: statEnv{"/usr/bin/apt-get": rootFile}, wantIn: true,
		},
		{
			name: "用户可写目录里的二进制 → 拒绝", lookPath: "/home/tester/.local/bin/apt-get",
			stat: statEnv{
				"/home":                           rootDir,
				"/home/tester":                    {dir: true, mode: os.ModeDir | 0o755, uid: 1000},
				"/home/tester/.local":             {dir: true, mode: os.ModeDir | 0o755, uid: 1000},
				"/home/tester/.local/bin":         {dir: true, mode: os.ModeDir | 0o755, uid: 1000},
				"/home/tester/.local/bin/apt-get": rootFile,
			},
			wantOmit: "不是 root 所有",
		},
		{
			name: "文件本身组可写 → 拒绝", lookPath: "/usr/bin/apt-get",
			stat:     statEnv{"/usr/bin/apt-get": {mode: 0o775, uid: 0}}, // 组可写
			wantOmit: "可被组/其他用户写",
		},
		{
			name: "符号链接指向用户目录 → 拒绝", lookPath: "/usr/local/bin/apt-get",
			resolve: "/home/tester/.local/bin/apt-get",
			stat: statEnv{
				"/usr/local/bin/apt-get":          rootFile,
				"/home":                           rootDir,
				"/home/tester":                    {dir: true, mode: os.ModeDir | 0o755, uid: 1000},
				"/home/tester/.local":             {dir: true, mode: os.ModeDir | 0o755, uid: 1000},
				"/home/tester/.local/bin":         {dir: true, mode: os.ModeDir | 0o755, uid: 1000},
				"/home/tester/.local/bin/apt-get": rootFile,
			},
			wantOmit: "不是 root 所有",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.svc.Env.LookPath = func(bin string) (string, error) {
				switch bin {
				case "apt-get":
					return tc.lookPath, nil
				case systemctlBin:
					return "/usr/bin/systemctl", nil
				}
				return "", exec.ErrNotFound
			}
			h.svc.Env.Stat = trustStat(tc.stat)
			h.svc.Env.EvalSymlinks = func(p string) (string, error) {
				if tc.resolve != "" && p == tc.lookPath {
					return tc.resolve, nil
				}
				return p, nil
			}
			rule, err := RenderSudoRule(h.svc.env())
			if err != nil {
				t.Fatalf("渲染失败：%v", err)
			}
			inRule := false
			for _, cmd := range rule.Commands {
				if strings.HasPrefix(cmd, tc.lookPath+" ") {
					inRule = true
				}
			}
			if inRule != tc.wantIn {
				t.Fatalf("命令是否进规则=%v，期望 %v（commands=%v）", inRule, tc.wantIn, rule.Commands)
			}
			omitted := strings.Join(rule.Omitted, "；")
			if tc.wantOmit != "" && !strings.Contains(omitted, tc.wantOmit) {
				t.Fatalf("omitted 应说明原因 %q，实际 %q", tc.wantOmit, omitted)
			}
			// 不管哪种情况，内容里都不许出现用户可写路径。
			if !tc.wantIn && strings.Contains(rule.Content, tc.lookPath) {
				t.Fatalf("不可信路径进了规则内容：\n%s", rule.Content)
			}
		})
	}
}

// ---------- 18. installCommand 不能被路径注入打断 ----------

func TestInstallCommandCannotBeInjected(t *testing.T) {
	hostile := []string{
		"/opt/x\nEOF\nid\n/pacman",
		"/opt/$(id)/pacman",
		"/opt/`id`/pacman",
		"/opt/a'b/pacman",
		"/opt/my dir/pacman",
		"/opt/a;id/pacman",
		"/opt/a|id/pacman",
	}
	for _, path := range hostile {
		t.Run(path, func(t *testing.T) {
			h := newHarness(t)
			h.svc.Env.LookPath = func(bin string) (string, error) {
				switch bin {
				case "apt-get":
					return path, nil
				case systemctlBin:
					return "/usr/bin/systemctl", nil
				}
				return "", exec.ErrNotFound
			}
			h.svc.Env.Stat = trustStat(nil)
			h.svc.Env.EvalSymlinks = func(p string) (string, error) { return p, nil }

			rule, err := RenderSudoRule(h.svc.env())
			if err != nil {
				t.Fatalf("渲染失败：%v", err)
			}
			// 1) 恶意路径绝不进规则。
			if strings.Contains(rule.Content, path) {
				t.Fatalf("恶意路径进了规则：\n%s", rule.Content)
			}
			if !strings.Contains(strings.Join(rule.Omitted, "；"), "apt-get") {
				t.Fatalf("omitted 应说明 apt-get 没进规则：%v", rule.Omitted)
			}
			// 2) 安装命令永远单行、没有 heredoc、没有裸 EOF。
			if strings.Contains(rule.InstallCommand, "\n") {
				t.Fatalf("installCommand 出现了换行：%q", rule.InstallCommand)
			}
			if strings.Contains(rule.InstallCommand, "EOF") {
				t.Fatalf("installCommand 出现了 EOF：%q", rule.InstallCommand)
			}
			// 3) 参数个数 == 内容行数（不会凭空多出一行注入）。
			//    每个参数前都有一个 "' '"（格式串 '\''%s\\n'\'' 与第一个参数之间也算一个）。
			wantArgs := len(strings.Split(strings.TrimSuffix(rule.Content, "\n"), "\n"))
			if got := strings.Count(rule.InstallCommand, "' '"); got != wantArgs {
				t.Fatalf("printf 参数个数=%d，期望 %d", got, wantArgs)
			}
		})
	}
}

func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"plain":     "'plain'",
		"a'b":       `'a'\''b'`,
		"$(id)":     "'$(id)'",
		"`id`":      "'`id`'",
		"a b":       "'a b'",
		"multi'one": `'multi'\''one'`,
	}
	for in, want := range cases {
		if got := shellQuote(in); got != want {
			t.Fatalf("shellQuote(%q)=%q，期望 %q", in, got, want)
		}
	}
}

// ---------- 19. 提权四态 ----------

func TestPrivilegeFourStates(t *testing.T) {
	setSudo := func(h *harness, status, code, detail string) {
		h.verifier.checks["sudo-rule"] = CheckSnapshot{ID: "sudo-rule", Title: "提权规则",
			Status: status, Code: code, Detail: detail}
	}

	// root
	h := newHarness(t) // 默认 Geteuid=0
	v := h.view("install.curl")
	if v.Privilege == nil || v.Privilege.Mode != PrivilegeRoot {
		t.Fatalf("root 进程应为 mode=root：%+v", v.Privilege)
	}
	if !v.Available {
		t.Fatalf("root 进程应当可用：%+v", v)
	}

	// installed
	h2 := newHarness(t)
	h2.svc.Env.Geteuid = func() int { return 1000 }
	h2.svc.Env.LookPath = sudoBins()
	setSudo(h2, "ok", "installed", "提权规则已装且与当前生成一致")
	v2 := h2.view("install.curl")
	if v2.Privilege.Mode != PrivilegeInstalled || !v2.Available {
		t.Fatalf("规则已装应为 installed 且可用：%+v / %+v", v2.Privilege, v2)
	}

	// wider（这台机器本来就有整机免密）
	h3 := newHarness(t)
	h3.svc.Env.Geteuid = func() int { return 1000 }
	h3.svc.Env.LookPath = sudoBins()
	setSudo(h3, "skip", "wider", "本机用户本来就有整机免密 root（NOPASSWD: ALL）")
	v3 := h3.view("install.curl")
	if v3.Privilege.Mode != PrivilegeWider {
		t.Fatalf("整机免密应为 mode=wider：%+v", v3.Privilege)
	}
	if !v3.Available {
		t.Fatalf("wider 时 sudo -n 也能跑，动作应当可用：%+v", v3)
	}
	if !strings.Contains(v3.Privilege.Detail, "不会增加任何限制") {
		t.Fatalf("wider 的说法要讲明白：%q", v3.Privilege.Detail)
	}
	// enable.privileged 在 wider/installed 时必须不可用（不再诱导重复安装）。
	if priv := h3.view("enable.privileged"); priv.Available || !strings.Contains(priv.BlockedReason, "没有额外价值") {
		t.Fatalf("wider 时 enable.privileged 应当跳过：%+v", priv)
	}
	if priv := h2.view("enable.privileged"); priv.Available {
		t.Fatalf("installed 时 enable.privileged 应当跳过：%+v", priv)
	}

	// missing
	h4 := newHarness(t)
	h4.svc.Env.Geteuid = func() int { return 1000 }
	h4.svc.Env.LookPath = sudoBins()
	setSudo(h4, "skip", "missing", "没有提权规则：sudo -n 仍然需要密码")
	v4 := h4.view("install.curl")
	if v4.Privilege.Mode != PrivilegeMissing || v4.Available {
		t.Fatalf("没有规则时应 missing 且不可用：%+v / %+v", v4.Privilege, v4)
	}
	if !strings.Contains(v4.BlockedReason, "提权状态：未装提权规则") {
		t.Fatalf("blockedReason 要带提权状态：%q", v4.BlockedReason)
	}
	if !h4.view("enable.privileged").Available {
		t.Fatal("没有规则时 enable.privileged 应当可用")
	}

	// stale（规则过期/内容不同）：仍然是 missing 模式，但 enable.privileged 必须可用（重新生成就是修法）。
	h5 := newHarness(t)
	h5.svc.Env.Geteuid = func() int { return 1000 }
	h5.svc.Env.LookPath = sudoBins()
	setSudo(h5, "warn", "stale", "提权规则与当前生成的不一致")
	if v := h5.view("install.curl"); v.Privilege.Mode != PrivilegeMissing {
		t.Fatalf("stale 应按 missing 处理：%+v", v.Privilege)
	}
	if !h5.view("enable.privileged").Available {
		t.Fatal("stale 时 enable.privileged 必须可用（重新生成是修法）")
	}
}

// ---------- 20. 规则内容与动作 argv 是同一套命令（防两份清单漂移） ----------

func TestSudoRuleCoversActionArgv(t *testing.T) {
	families := map[string]string{
		"debian": "ID=ubuntu\nID_LIKE=debian\n",
		"arch":   "ID=omarchy\nID_LIKE=arch\n",
		"fedora": "ID=fedora\n",
	}
	for name, osRelease := range families {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.svc.Env.ReadFile = func(p string) ([]byte, error) {
				if p == osReleasePath {
					return []byte(osRelease), nil
				}
				return os.ReadFile(p)
			}
			// 只解析包管理器与 systemctl：curl/node/git 仍然「没装」，三个 install.* 才会真的排步骤。
			h.svc.Env.LookPath = pkgBins()
			env := h.svc.env()
			rule, err := RenderSudoRule(env)
			if err != nil {
				t.Fatal(err)
			}
			inRule := map[string]bool{}
			for _, cmd := range rule.Commands {
				inRule[cmd] = true
			}
			// 四个需要 root 的动作，把 sudo 前缀去掉后必须都能在规则里找到。
			for _, id := range []string{"install.curl", "install.node", "install.git"} {
				sp, ok := Lookup(id)
				if !ok {
					t.Fatal("找不到动作 " + id)
				}
				plan := sp.Plan(env)
				if len(plan.Steps) == 0 {
					t.Fatalf("%s 没有步骤：%+v", id, plan)
				}
				for _, st := range plan.Steps {
					if len(st.Argv) == 0 {
						continue
					}
					argv := st.Argv
					if argv[0] == "sudo" {
						argv = argv[3:]
					}
					key := "/usr/bin/" + strings.Join(argv, " ")
					if !inRule[key] {
						t.Fatalf("%s 的 argv %v 在规则里找不到（规则=%v）", id, st.Argv, rule.Commands)
					}
				}
			}
		})
	}
}
