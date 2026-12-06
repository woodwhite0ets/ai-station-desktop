package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

type fakeDirInfo struct{}

func (fakeDirInfo) Name() string       { return "systemd" }
func (fakeDirInfo) Size() int64        { return 0 }
func (fakeDirInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (fakeDirInfo) ModTime() time.Time { return time.Time{} }
func (fakeDirInfo) IsDir() bool        { return true }
func (fakeDirInfo) Sys() any           { return nil }

// defaultChecks 是一份「什么都还差」的体检：六个动作的 verifyCheckId 全在 warn / ok 上。
func defaultChecks() map[string]CheckSnapshot {
	return map[string]CheckSnapshot{
		"curl":        {ID: "curl", Title: "curl 或 wget 可用", Status: "warn", Detail: "PATH 里没有 curl 也没有 wget"},
		"node":        {ID: "node", Title: "Node.js 可用", Status: "warn", Detail: "PATH 里没有 node"},
		"git":         {ID: "git", Title: "git 可用", Status: "warn", Detail: "PATH 里没有 git"},
		"token":       {ID: "token", Title: "访问令牌（跨机访问必需）", Status: "warn", Detail: "回环 + 无 token"},
		"listen-addr": {ID: "listen-addr", Title: "监听地址收敛到回环", Status: "ok", Detail: "监听 127.0.0.1:7777"},
		"systemd":     {ID: "systemd", Title: "systemd 可用（服务状态可判定）", Status: "ok", Detail: "systemd 可用"},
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
			if p == systemdRunDirPath {
				return fakeDirInfo{}, nil
			}
			return os.Stat(p)
		},
		Geteuid: func() int { return 0 },
		Getenv:  func(string) string { return "" },
		LookupUser: func() (string, string, string, error) {
			return "tester", "1000", "/home/tester", nil
		},
		Rand:     bytes.NewReader(bytes.Repeat([]byte{0x0f}, 64)),
		Now:      func() time.Time { return time.Date(2026, 12, 6, 21, 4, 11, 0, time.UTC) },
		UnitPath: filepath.Join(dir, "ai-stationd.service"),
	}
	h.svc = svc
	return h
}

func (h *harness) local() Source { return Source{Addr: "127.0.0.1:54321"} }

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
	if len(ids) != 14 {
		t.Fatalf("体检返回了 %d 条检查，期望 14：%v", len(ids), ids)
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
	ids := make([]string, 0, 14)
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
	if !strings.Contains(res.Error, "总时长") {
		t.Fatalf("error 应说明总时长上限：%q", res.Error)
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
	if !tb.dropped {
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
		if v.BlockedReason != "不认识的发行版，请手动安装" {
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
		if v := h.view("install.git"); v.Available || v.BlockedReason != "不认识的发行版，请手动安装" {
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
	// 已有配置：其它字段必须原样保留，权限位也必须保留。
	original := `{
  "addr": "127.0.0.1:7777",
  "servicesPath": "/data/infra/services.json",
  "wgInterface": "wg0",
  "wgPeerNames": {"abc": "ipad"},
  "token": ""
}
`
	if err := os.WriteFile(h.cfgPath, []byte(original), 0o600); err != nil {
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
		t.Fatalf("config.json 权限=%o，期望 600", perm)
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

	// 响应里绝不出现 token 本身。
	if strings.Contains(res.Steps[0].Output, token) {
		t.Fatal("步骤输出里泄漏了 token")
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
