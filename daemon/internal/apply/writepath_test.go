package apply

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ai-station-desktop/daemon/internal/agents"
	"ai-station-desktop/daemon/internal/execute"
	"ai-station-desktop/daemon/internal/stack"
)

// 这个文件补的是「真的会改动用户机器」那三条写盘路径的测试：
// install（下载/解包/建链接）、service（unit/冲突/降级）、agents（合并/备份/权限/软链）。
// 复审报告指出它们此前一条测试都没有，这是这个 PR 里风险最高的部分。

// ---------- 测试脚手架 ----------

type harness struct {
	t    *testing.T
	r    *runner
	out  *bytes.Buffer
	errb *bytes.Buffer
	home string
	// runs 记录执行过的 argv（降级启动之外的子进程都走它）。
	runs [][]string
	// fetches 记录下载过的 URL。
	fetches []string
}

func newHarness(t *testing.T, mutate func(*Options)) *harness {
	t.Helper()
	home := t.TempDir()
	h := &harness{t: t, out: &bytes.Buffer{}, errb: &bytes.Buffer{}, home: home}
	opt := Options{
		Stack:    "orca",
		Yes:      true,
		Out:      h.out,
		Err:      h.errb,
		Home:     home,
		PathEnv:  "/usr/bin:/bin",
		StateDir: filepath.Join(home, ".local", "state", "ai-station"),
		LANAddr:  "192.168.1.9",
		Now:      func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) },
		Runner: func(ctx context.Context, argv []string) (int, []byte, error) {
			h.runs = append(h.runs, argv)
			return 0, nil, nil
		},
		Fetch: func(ctx context.Context, url string) ([]byte, error) {
			h.fetches = append(h.fetches, url)
			return nil, fmt.Errorf("测试里不该下载：%s", url)
		},
	}
	if mutate != nil {
		mutate(&opt)
	}
	r := &runner{
		opt:        opt,
		out:        opt.Out,
		errw:       opt.Err,
		now:        opt.Now,
		home:       home,
		pathEn:     opt.PathEnv,
		state:      &State{SchemaVersion: 1, Stack: "orca"},
		stepBudget: execute.Options{StepTimeout: 10 * time.Second, TotalTimeout: time.Minute},
		selected:   map[string]bool{},
		lanAddr:    "192.168.1.9",
		statuses:   map[string]stack.Status{},
		statePath:  filepath.Join(opt.StateDir, "apply.state.json"),
		logPath:    filepath.Join(opt.StateDir, "apply-test.log"),
		agent:      &agents.Set{},
	}
	r.det = stack.NewDetector()
	r.det.Home = home
	h.r = r
	return h
}

func (h *harness) path(rel string) string { return filepath.Join(h.home, rel) }

func (h *harness) write(rel, body string, mode os.FileMode) string {
	h.t.Helper()
	p := h.path(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		h.t.Fatal(err)
	}
	return p
}

// tarGz 造一个「唯一顶层目录 + 若干文件」的 tar.gz（与上游 orca server 包同形状）。
func tarGz(t *testing.T, topDir string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: topDir + "/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	for _, name := range names {
		body := files[name]
		hdr := &tar.Header{Name: topDir + "/" + name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func releaseRecipe() *stack.Recipe {
	return &stack.Recipe{
		ID:    "orca",
		Title: "Orca 工作台",
		Kind:  stack.KindUser,
		Install: []stack.Step{{
			Installer: stack.InstallerReleaseBinary,
			Repo:      "stablyai/orca",
			Asset:     "orca-server-linux-{arch}.tar.gz",
			ArchMap:   map[string]string{"amd64": "x64", "arm64": "arm64"},
			Format:    "tar.gz",
			ExtractTo: "~/.local/opt/orca",
			Link:      "~/.local/bin/orca-ide",
		}},
		Verify:  []stack.Check{{Kind: "path", Path: "~/.local/bin/orca-ide"}},
		Builtin: true,
	}
}

// ---------- install：解包 / 剥顶层 / 建链接 / 已存在不重复下载 ----------

func TestInstallReleaseBinaryExtractsStripsAndLinks(t *testing.T) {
	body := tarGz(t, "orca-server-1.4.292-linux-"+runtime.GOARCH, map[string]string{
		"bin/orca-ide":     "#!/bin/sh\necho 1.4.292\n",
		"orcad/out/x.json": "{}",
	})
	h := newHarness(t, func(o *Options) {
		o.Fetch = func(ctx context.Context, url string) ([]byte, error) { return body, nil }
	})
	if err := h.r.install(context.Background(), releaseRecipe()); err != nil {
		t.Fatalf("install 失败：%v\n%s", err, h.out)
	}
	// 剥掉唯一顶层目录：落到 ~/.local/opt/orca/{bin,orcad}，不是 ~/.local/opt/orca/<tarball 顶层>/
	if _, err := os.Stat(h.path(".local/opt/orca/bin/orca-ide")); err != nil {
		t.Fatalf("解包没剥顶层目录：%v", err)
	}
	if _, err := os.Stat(h.path(".local/opt/orca/" + "orca-server-1.4.292-linux-" + runtime.GOARCH)); err == nil {
		t.Fatal("顶层目录没被剥掉")
	}
	// link 落点：<extractTo>/bin/<link 的 basename>，且是符号链接
	link := h.path(".local/bin/orca-ide")
	fi, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("link 没建：%v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("link 必须是符号链接（启动器靠 readlink -f 找同级 runtimes/）")
	}
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if target != h.path(".local/opt/orca/bin/orca-ide") {
		t.Fatalf("link 指向 %q，期望 %q", target, h.path(".local/opt/orca/bin/orca-ide"))
	}
}

func TestInstallReleaseBinaryRejectsBadSHAAndLeavesNothing(t *testing.T) {
	body := tarGz(t, "orca-server-1.4.292", map[string]string{"bin/orca-ide": "x"})
	recipe := releaseRecipe()
	recipe.Install[0].SHA256Asset = "sums.txt"
	h := newHarness(t, func(o *Options) {
		o.Fetch = func(ctx context.Context, url string) ([]byte, error) {
			if strings.HasSuffix(url, "sums.txt") {
				return []byte(strings.Repeat("0", 64) + "  orca-server-linux-x64.tar.gz\n"), nil
			}
			return body, nil
		}
	})
	err := h.r.install(context.Background(), recipe)
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("校验失败必须报错并停手：%v", err)
	}
	if _, statErr := os.Stat(h.path(".local/opt/orca")); statErr == nil {
		t.Fatal("校验失败时不该有任何落盘")
	}
}

// 「已在位就不重复下载」：detect 命中后 applyComponent 根本不进 install。
func TestApplyComponentSkipsInstallWhenInstalled(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Fetch = func(ctx context.Context, url string) ([]byte, error) {
			t.Fatalf("已在位时不该下载：%s", url)
			return nil, nil
		}
	})
	recipe := releaseRecipe()
	recipe.Verify = []stack.Check{{Kind: "path", Path: "~/.local/opt/orca"}}
	if err := os.MkdirAll(h.path(".local/opt/orca"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.r.det.ListDir = func(string) ([]string, error) { return []string{"bin"}, nil }
	err := h.r.applyComponent(context.Background(), recipe, stack.Status{
		ID: "orca", Installed: true, Evidence: []string{"二进制 /x/orca-ide"},
	})
	if err != nil {
		t.Fatalf("applyComponent 不该失败：%v\n%s", err, h.out)
	}
	if len(h.fetches) != 0 {
		t.Fatalf("已在位还下载了 %d 次", len(h.fetches))
	}
	if !strings.Contains(h.out.String(), "install: 跳过") {
		t.Fatalf("输出要说明跳过：\n%s", h.out)
	}
}

// ---------- service：unit 内容 / 冲突不覆盖 / 无 systemd 降级 ----------

func serviceRecipe(enable bool) *stack.Recipe {
	return &stack.Recipe{
		ID:    "magpie",
		Title: "模型网关",
		Kind:  stack.KindUser,
		Service: &stack.ServiceSpec{
			Manager: stack.ServiceSystemdUser,
			Unit:    "magpie",
			Exec:    "~/.local/bin/magpie",
			Args:    []string{"serve", "--web=0.0.0.0:3430"},
			Env:     map[string]string{"PATH": stack.ServicePathPlaceholder},
			Enable:  enable,
		},
		Verify:  []stack.Check{{Kind: "tcp", Port: 3430}},
		Builtin: true,
	}
}

func TestEnsureServiceWritesUnitMatchingContract(t *testing.T) {
	h := newHarness(t, nil)
	ready := true
	h.r.sdReady = &ready
	recipe := serviceRecipe(true)
	// verify 阶段要过：让 tcp 探测成功。
	h.r.det.Dial = func(string, string, time.Duration) error { return nil }
	if err := h.r.ensureService(context.Background(), recipe); err != nil {
		t.Fatalf("ensureService 失败：%v\n%s", err, h.out)
	}
	unitPath := h.path(".config/systemd/user/magpie.service")
	got, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("unit 没写出来：%v", err)
	}
	want := RenderUnit(recipe, h.path(".local/bin/magpie"), recipe.Service.Args, "/usr/bin:/bin")
	if string(got) != string(want) {
		t.Fatalf("unit 内容与渲染器不一致：\n实际：\n%s\n期望：\n%s", got, want)
	}
	if !strings.Contains(string(got), `Environment="PATH=/usr/bin:/bin"`) {
		t.Fatalf("PATH 必须是装配时的值：\n%s", got)
	}
	// 命令顺序：先只读探活 is-active，再 daemon-reload，最后 enable --now
	wantRuns := []string{
		"systemctl --user is-active magpie.service",
		"systemctl --user daemon-reload",
		"systemctl --user enable --now magpie.service",
	}
	if len(h.runs) != len(wantRuns) {
		t.Fatalf("systemctl 调用不对：%v", h.runs)
	}
	for i, w := range wantRuns {
		if got := strings.Join(h.runs[i], " "); got != w {
			t.Fatalf("第 %d 条 systemctl 是 %q，期望 %q", i+1, got, w)
		}
	}
}

func TestEnsureServiceRefusesToOverwriteDifferentUnit(t *testing.T) {
	h := newHarness(t, nil)
	ready := true
	h.r.sdReady = &ready
	existing := "# 主人自己写的 unit\n[Service]\nExecStart=/usr/bin/magpie serve\n"
	p := h.write(".config/systemd/user/magpie.service", existing, 0o644)
	err := h.r.ensureService(context.Background(), serviceRecipe(true))
	if err == nil {
		t.Fatal("已有 unit 与配方不一致时必须报错（不覆盖）")
	}
	if !strings.Contains(err.Error(), "不覆盖") && !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("错误要说清是不覆盖：%v", err)
	}
	if !strings.Contains(err.Error(), "-ExecStart=/usr/bin/magpie serve") {
		t.Fatalf("要给行级差异（-旧行）：%v", err)
	}
	if !strings.Contains(err.Error(), "+ExecStart=") {
		t.Fatalf("要给行级差异（+新行）：%v", err)
	}
	after, _ := os.ReadFile(p)
	if string(after) != existing {
		t.Fatal("冲突时原文必须一个字节都不动")
	}
	if len(h.runs) != 0 {
		t.Fatalf("冲突时不该跑任何 systemctl：%v", h.runs)
	}
}

func TestEnsureServiceDegradesWithoutSystemdAndIsIdempotent(t *testing.T) {
	h := newHarness(t, nil)
	ready := false
	h.r.sdReady = &ready
	started := 0
	fakePID := os.Getpid() // 必须是一个真活着的 pid：readPID 会用 signal 0 探活
	h.r.startFn = func(execPath string, args, env []string, logPath string) (int, error) {
		started++
		if execPath != h.path(".local/bin/magpie") {
			t.Fatalf("降级启动的 exec 不对：%q", execPath)
		}
		return fakePID, nil
	}
	h.r.det.Dial = func(string, string, time.Duration) error { return nil }
	recipe := serviceRecipe(true)
	if err := h.r.ensureService(context.Background(), recipe); err != nil {
		t.Fatalf("降级路径不该失败：%v\n%s", err, h.out)
	}
	if started != 1 {
		t.Fatalf("应当启动一次，实际 %d", started)
	}
	if _, err := os.Stat(h.path(".config/systemd/user/magpie.service")); err == nil {
		t.Fatal("没有 systemd 时不该写 unit（不许假装写好了）")
	}
	pidBody, err := os.ReadFile(filepath.Join(filepath.Dir(h.r.statePath), "magpie.service.pid"))
	if err != nil || strings.TrimSpace(string(pidBody)) != fmt.Sprint(fakePID) {
		t.Fatalf("pid 文件不对：%v %q", err, pidBody)
	}
	if !strings.Contains(h.out.String(), "不随开机自启") {
		t.Fatalf("降级要说清代价：\n%s", h.out)
	}
	if !h.r.res.DegradedContains("magpie.service") {
		t.Fatal("降级要记进 Result.Degraded")
	}
	// 幂等：同一次运行里再调一次（pid 还活着）→ 不重复起
	if err := h.r.ensureService(context.Background(), recipe); err != nil {
		t.Fatal(err)
	}
	if started != 1 {
		t.Fatalf("pid 还活着时不该重复启动，实际 %d 次", started)
	}
}

func TestEnsureServiceNoSystemdEnableFalseDoesNotStart(t *testing.T) {
	h := newHarness(t, nil)
	ready := false
	h.r.sdReady = &ready
	h.r.startFn = func(string, []string, []string, string) (int, error) {
		t.Fatal("enable=false 时不该启动")
		return 0, nil
	}
	h.r.det.Dial = func(string, string, time.Duration) error { return nil }
	if err := h.r.ensureService(context.Background(), serviceRecipe(false)); err != nil {
		t.Fatalf("enable=false 不该失败：%v", err)
	}
	if !strings.Contains(h.out.String(), "enable=false") {
		t.Fatalf("要说清 enable=false 的语义：\n%s", h.out)
	}
}

// DegradedContains 是测试用的小助手（Result.Degraded 是 []string）。
func (res Result) DegradedContains(unit string) bool {
	for _, u := range res.Degraded {
		if u == unit {
			return true
		}
	}
	return false
}

// ---------- agents：只改点名键 / 备份 / 幂等 / 停手 / 软链 / 权限 ----------

const testKey = "sk-lan-TESTKEY-9f8e7d6c5b4a"

func claudeAgent() *agents.Agent {
	return &agents.Agent{
		ID:    "claude",
		Title: "Claude Code",
		Configure: agents.Configure{
			Format: agents.FormatJSONMerge,
			Path:   "~/.claude/settings.json",
			Set: map[string]string{
				"env.ANTHROPIC_BASE_URL":   "{{gateway.baseUrl}}",
				"env.ANTHROPIC_AUTH_TOKEN": "{{gateway.key}}",
			},
		},
		Verify:  []agents.Check{{Kind: "presence"}},
		Builtin: true,
	}
}

func testGateway() gateway {
	return gateway{BaseURL: "http://127.0.0.1:3425", Key: testKey, Note: "caller-keys.json 的第 1 条"}
}

func TestWireAgentBacksUpAndIsIdempotent(t *testing.T) {
	h := newHarness(t, nil)
	orig := "{\n  \"theme\": \"dark\",\n  \"env\": { \"OTHER\": \"keep\" }\n}\n"
	p := h.write(".claude/settings.json", orig, 0o644)
	if err := h.r.wireAgent(context.Background(), claudeAgent(), testGateway()); err != nil {
		t.Fatalf("接线失败：%v\n%s", err, h.out)
	}
	body, _ := os.ReadFile(p)
	if !strings.Contains(string(body), "ANTHROPIC_AUTH_TOKEN") || !strings.Contains(string(body), testKey) {
		t.Fatalf("点名的键没写进去：\n%s", body)
	}
	if !strings.Contains(string(body), `"OTHER": "keep"`) {
		t.Fatalf("未点名的键被改了：\n%s", body)
	}
	// 备份：0600，内容 = 原文
	matches, _ := filepath.Glob(p + ".bak-*")
	if len(matches) != 1 {
		t.Fatalf("应当恰好一个备份，实际 %v", matches)
	}
	bak, _ := os.ReadFile(matches[0])
	if string(bak) != orig {
		t.Fatalf("备份内容必须是原文：\n%s", bak)
	}
	if fi, _ := os.Stat(matches[0]); fi.Mode().Perm() != 0o600 {
		t.Fatalf("备份权限=%04o，期望 0600", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("含 key 的文件权限=%04o，期望 0600", fi.Mode().Perm())
	}
	// 幂等：第二次不写、不再备份
	before := int64(len(body))
	if err := h.r.wireAgent(context.Background(), claudeAgent(), testGateway()); err != nil {
		t.Fatalf("第二次接线失败：%v", err)
	}
	matches2, _ := filepath.Glob(p + ".bak-*")
	if len(matches2) != 1 {
		t.Fatalf("幂等：不该产生第二个备份，实际 %v", matches2)
	}
	after, _ := os.ReadFile(p)
	if int64(len(after)) != before {
		t.Fatal("幂等：内容不该变")
	}
	if !strings.Contains(h.out.String(), "已是目标值") {
		t.Fatalf("要说清没有写：\n%s", h.out)
	}
}

func TestWireAgentChmodsEvenWhenNothingToWrite(t *testing.T) {
	h := newHarness(t, nil)
	if err := os.MkdirAll(filepath.Dir(h.r.logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// 已经是目标值（含 key），但权限是 0644：这正是「说了 →0600 却没做」的那个场景。
	p := h.write(".claude/settings.json", `{"env":{"ANTHROPIC_AUTH_TOKEN":"`+testKey+`","ANTHROPIC_BASE_URL":"http://127.0.0.1:3425"}}`, 0o644)
	if err := h.r.wireAgent(context.Background(), claudeAgent(), testGateway()); err != nil {
		t.Fatalf("接线失败：%v", err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("含 key 的文件必须真收紧到 0600，实际 %04o", fi.Mode().Perm())
	}
	if _, err := filepath.Glob(p + ".bak-*"); err == nil {
		// 内容没变就不该备份（备份只在写之前做）
		if m, _ := filepath.Glob(p + ".bak-*"); len(m) > 0 {
			t.Fatalf("内容没变却备份了：%v", m)
		}
	}
	if !strings.Contains(h.out.String(), "已 chmod") {
		t.Fatalf("要说清真的 chmod 了：\n%s", h.out)
	}
	// 契约 §2.6 规则 5：原权限要记进日志（真实运行里 openLog 已经建好目录）
	audit, err := os.ReadFile(h.r.logPath)
	if err != nil {
		t.Fatalf("应当写了审计行：%v", err)
	}
	if !strings.Contains(string(audit), "chmod 0600（原 0644）") {
		t.Fatalf("审计里要记原权限：\n%s", audit)
	}
}

func TestWireAgentDryRunSaysWillChmodAndWritesNothing(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.DryRun = true })
	p := h.write(".claude/settings.json", `{"env":{"ANTHROPIC_AUTH_TOKEN":"`+testKey+`","ANTHROPIC_BASE_URL":"http://127.0.0.1:3425"}}`, 0o644)
	if err := h.r.wireAgent(context.Background(), claudeAgent(), testGateway()); err != nil {
		t.Fatalf("dry-run 不该失败：%v", err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("dry-run 不许改权限，实际 %04o", fi.Mode().Perm())
	}
	if !strings.Contains(h.out.String(), "会 chmod") {
		t.Fatalf("dry-run 要说实话：\n%s", h.out)
	}
}

func TestWireAgentStopsOnParseFailure(t *testing.T) {
	h := newHarness(t, nil)
	broken := "{\n  \"env\": {\n    \"A\": 1,\n  }\n}\n" // 尾逗号：契约明确不接受
	p := h.write(".claude/settings.json", broken, 0o600)
	err := h.r.wireAgent(context.Background(), claudeAgent(), testGateway())
	if err == nil {
		t.Fatal("解析失败必须停手")
	}
	if !strings.Contains(err.Error(), "行") {
		t.Fatalf("错误要指出行号：%v", err)
	}
	after, _ := os.ReadFile(p)
	if string(after) != broken {
		t.Fatal("解析失败时原文必须一个字节都不动")
	}
	if m, _ := filepath.Glob(p + ".bak-*"); len(m) > 0 {
		t.Fatalf("解析失败时不该备份（还没到写那一步）：%v", m)
	}
}

// 软链：写到它指向的真实文件，链接本身保持是链接。
func TestWireAgentFollowsSymlinkAndKeepsIt(t *testing.T) {
	h := newHarness(t, nil)
	target := h.write("dotfiles/claude/settings.json", "{\n  \"env\": { \"OTHER\": \"keep\" }\n}\n", 0o644)
	linkPath := h.path(".claude/settings.json")
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatal(err)
	}
	if err := h.r.wireAgent(context.Background(), claudeAgent(), testGateway()); err != nil {
		t.Fatalf("接线失败：%v\n%s", err, h.out)
	}
	fi, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("软链被替换成普通文件了（rename 到链接路径的经典坑）")
	}
	if got, _ := os.Readlink(linkPath); got != target {
		t.Fatalf("软链被改指向：%q", got)
	}
	body, _ := os.ReadFile(target)
	if !strings.Contains(string(body), testKey) {
		t.Fatalf("真实目标没被改：\n%s", body)
	}
	if !strings.Contains(string(body), `"OTHER": "keep"`) {
		t.Fatalf("未点名的键被改了：\n%s", body)
	}
	// 备份要落在真实目标旁边（用户备份的是 dotfiles 里那份）
	if m, _ := filepath.Glob(target + ".bak-*"); len(m) != 1 {
		t.Fatalf("备份应当落在真实目标旁边，实际 %v", m)
	}
}

// env-append 冲突：不打印任何一侧的值（两边都可能是 key）。
func TestEnvAppendConflictPrintsNoValues(t *testing.T) {
	h := newHarness(t, nil)
	oldKey := "sk-old-user-key-1111"
	envPath := h.write(".gemini/.env", "GEMINI_API_KEY="+oldKey+"\n", 0o600)
	agent := &agents.Agent{
		ID:    "gemini",
		Title: "Gemini CLI",
		Configure: agents.Configure{
			Format: agents.FormatEnvAppend,
			Path:   "~/.gemini/.env",
			Set:    map[string]string{"GEMINI_API_KEY": "{{gateway.key}}", "GOOGLE_GEMINI_BASE_URL": "{{gateway.baseUrl}}"},
		},
		Verify:  []agents.Check{{Kind: "presence"}},
		Builtin: true,
	}
	err := h.r.wireAgent(context.Background(), agent, testGateway())
	if err == nil {
		t.Fatal("同名键值不同必须停手")
	}
	msg := err.Error() + h.out.String() + h.errb.String()
	if strings.Contains(msg, testKey) {
		t.Fatalf("错误里出现了网关 key 明文：%s", msg)
	}
	if strings.Contains(msg, oldKey) {
		t.Fatalf("错误里出现了用户原有的 key 明文：%s", msg)
	}
	if !strings.Contains(err.Error(), "GEMINI_API_KEY") || !strings.Contains(err.Error(), "第 1 行") {
		t.Fatalf("要报键名与行号：%v", err)
	}
	if body, _ := os.ReadFile(envPath); strings.Contains(string(body), testKey) {
		t.Fatalf("冲突时不该写入任何内容：\n%s", body)
	}
}

// ---------- agents 失败必须影响退出码与汇总 ----------

func TestAgentsFailureFailsWholeRun(t *testing.T) {
	home := t.TempDir()
	// 一份坏掉的 claude 配置：接线必失败。
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude/settings.json"), []byte("{\n  \"a\": 1,\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 网关 key 文件（0600）+ 一个「已安装」的 claude 可执行文件。
	if err := os.MkdirAll(filepath.Join(home, ".config/magpie"), 0o700); err != nil {
		t.Fatal(err)
	}
	keys := `[{"id":"k1","name":"lan","lan":true,"secret":"` + testKey + `"}]`
	if err := os.WriteFile(filepath.Join(home, ".config/magpie/caller-keys.json"), []byte(keys), 0o600); err != nil {
		t.Fatal(err)
	}

	out, errb := &bytes.Buffer{}, &bytes.Buffer{}
	det := fakeDetector(true)
	det.Home = home
	det.LookPath = func(name string) (string, error) {
		switch name {
		case "claude":
			return "/home/u/.local/bin/claude", nil
		case "magpie":
			return "/home/u/.local/bin/magpie", nil // 网关在位，agent 段才会真的跑
		}
		return "", exec.ErrNotFound
	}
	det.Stat = func(string) error { return os.ErrNotExist }
	res, err := Run(context.Background(), Options{
		Stack:    "orca",
		Only:     []string{"kb"},
		Yes:      true,
		Out:      out,
		Err:      errb,
		Home:     home,
		PathEnv:  "/usr/bin:/bin",
		StateDir: filepath.Join(home, ".local/state/ai-station"),
		Detector: det,
		Runner: func(ctx context.Context, argv []string) (int, []byte, error) {
			return 0, nil, nil
		},
		Now: func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("kb 组件本身应当成功，返回的应是「agent 失败」而不是用法错误：%v", err)
	}
	if res.Failed == "" {
		t.Fatalf("agent 接线失败必须让整次装配失败（否则退出码 0）：\n%s", out)
	}
	if len(res.AgentsFailed) != 1 || res.AgentsFailed[0] != "claude" {
		t.Fatalf("Result 里要能看出哪个 agent 失败：%+v", res.AgentsFailed)
	}
	text := out.String()
	if !strings.Contains(text, "✗ claude") {
		t.Fatalf("过程要指出是哪个 agent：\n%s", text)
	}
	if !strings.Contains(text, "✗ 失败（agent 接线）") {
		t.Fatalf("汇总要单列 agent 失败，不能只说「组件全绿」：\n%s", text)
	}
	if !strings.Contains(text, "agent 接线：0 通过、1 失败") {
		t.Fatalf("汇总要给 agent 的通过/失败数：\n%s", text)
	}
	if strings.Contains(text, "✓ 档位 orca 的组件都通过验收。") && !strings.Contains(text, "✗ 失败（agent 接线）") {
		t.Fatalf("不许用「组件全绿」代表整条链路绿：\n%s", text)
	}
	if strings.Contains(text, testKey) {
		t.Fatalf("输出里出现了 key 明文：\n%s", text)
	}
	// 组件本身应当记录为完成（kb 已装好），agent 失败不写进 agents 完成列表
	if len(res.Agents) != 0 {
		t.Fatalf("失败的 agent 不该算接线成功：%v", res.Agents)
	}
}

// ---------- key 全仓不外泄（成功 + 各类失败路径） ----------

func TestNoKeyPlaintextAnywhere(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, h *harness) *agents.Agent
	}{
		{
			name: "成功路径（json-merge 写入）",
			setup: func(t *testing.T, h *harness) *agents.Agent {
				h.write(".claude/settings.json", `{"env":{"OTHER":"keep"}}`, 0o644)
				return claudeAgent()
			},
		},
		{
			name: "解析失败路径",
			setup: func(t *testing.T, h *harness) *agents.Agent {
				h.write(".claude/settings.json", "{\n  \"a\": 1,\n}\n", 0o600)
				return claudeAgent()
			},
		},
		{
			name: "env-append 冲突路径",
			setup: func(t *testing.T, h *harness) *agents.Agent {
				h.write(".gemini/.env", "GEMINI_API_KEY=sk-old-2222\n", 0o600)
				return &agents.Agent{
					ID:    "gemini",
					Title: "Gemini CLI",
					Configure: agents.Configure{
						Format: agents.FormatEnvAppend,
						Path:   "~/.gemini/.env",
						Set:    map[string]string{"GEMINI_API_KEY": "{{gateway.key}}"},
					},
					Verify:  []agents.Check{{Kind: "presence"}},
					Builtin: true,
				}
			},
		},
		{
			name: "写入失败路径（父路径是文件）",
			setup: func(t *testing.T, h *harness) *agents.Agent {
				h.write(".claude", "i-am-a-file", 0o600) // ~/.claude 是文件 → 建目录必失败
				return claudeAgent()
			},
		},
		{
			name: "toml 文本级合并路径",
			setup: func(t *testing.T, h *harness) *agents.Agent {
				h.write(".codex/config.toml", "model = \"gpt-5\"\n", 0o600)
				return &agents.Agent{
					ID:    "codex",
					Title: "Codex",
					Configure: agents.Configure{
						Format: agents.FormatTOMLMerge,
						Path:   "~/.codex/config.toml",
						Set:    map[string]string{"openai_base_url": "{{gateway.baseUrl}}/backend-api/codex"},
					},
					Verify:  []agents.Check{{Kind: "presence"}},
					Builtin: true,
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, nil)
			agent := c.setup(t, h)
			h.r.rememberSecret(testKey) // 真实路径由 agentsPhase 登记；这里直接登记
			_ = h.r.wireAgent(context.Background(), agent, testGateway())

			// 所有面向用户的文本
			for _, text := range []string{h.out.String(), h.errb.String(), h.r.res.Failed, h.r.res.AgentsSkipped} {
				if strings.Contains(text, testKey) {
					t.Fatalf("输出里出现了 key 明文：\n%s", text)
				}
			}
			// 状态目录里的每个文件（日志/pid/state）
			_ = filepath.Walk(filepath.Join(h.home, ".local/state/ai-station"), func(p string, info os.FileInfo, err error) error {
				if err != nil || info.IsDir() {
					return nil
				}
				body, _ := os.ReadFile(p)
				if strings.Contains(string(body), testKey) {
					t.Fatalf("%s 里出现了 key 明文", p)
				}
				return nil
			})
			// 被写过的配置文件里当然有 key（那是它该在的唯一地方），但别的文件不许有
			_ = filepath.Walk(h.home, func(p string, info os.FileInfo, err error) error {
				if err != nil || info.IsDir() || !strings.HasSuffix(p, ".log") {
					return nil
				}
				body, _ := os.ReadFile(p)
				if strings.Contains(string(body), testKey) {
					t.Fatalf("%s 里出现了 key 明文", p)
				}
				return nil
			})
		})
	}
}

// 全流程（会写日志/状态）里也不许出现 key：日志只记 argv，argv 里没有 key。
func TestFullRunNeverLogsKey(t *testing.T) {
	home := t.TempDir()
	keys := `[{"id":"k1","lan":true,"secret":"` + testKey + `"}]`
	if err := os.MkdirAll(filepath.Join(home, ".config/magpie"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config/magpie/caller-keys.json"), []byte(keys), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude/settings.json"), []byte(`{"env":{"OTHER":"keep"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	det := fakeDetector(true)
	det.Home = home
	det.LookPath = func(name string) (string, error) {
		switch name {
		case "claude":
			return "/home/u/.local/bin/claude", nil
		case "magpie":
			return "/home/u/.local/bin/magpie", nil // 网关在位，agent 段才会真的跑
		}
		return "", exec.ErrNotFound
	}
	det.Stat = func(string) error { return os.ErrNotExist }
	res, err := Run(context.Background(), Options{
		Stack:    "orca",
		Only:     []string{"kb"},
		Yes:      true,
		Out:      out,
		Err:      out,
		Home:     home,
		PathEnv:  "/usr/bin:/bin",
		StateDir: filepath.Join(home, ".local/state/ai-station"),
		Detector: det,
		Runner:   func(ctx context.Context, argv []string) (int, []byte, error) { return 0, nil, nil },
		Now:      func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("用法/配方错误不该发生：%v", err)
	}
	if res.Failed != "" {
		t.Fatalf("这条路径应当成功：%s\n%s", res.Failed, out)
	}
	if strings.Contains(out.String(), testKey) {
		t.Fatalf("输出里出现 key 明文：\n%s", out)
	}
	logs, _ := filepath.Glob(filepath.Join(home, ".local/state/ai-station/apply-*.log"))
	if len(logs) == 0 {
		t.Fatal("应当写了审计日志")
	}
	for _, p := range logs {
		body, _ := os.ReadFile(p)
		if strings.Contains(string(body), testKey) {
			t.Fatalf("审计日志里出现 key 明文：%s\n%s", p, body)
		}
	}
	state, _ := os.ReadFile(filepath.Join(home, ".local/state/ai-station/apply.state.json"))
	if strings.Contains(string(state), testKey) {
		t.Fatalf("状态文件里出现 key 明文：\n%s", state)
	}
}

var _ = errors.Is

// ---------- dry-run 打印 unit 时 env 的值必须打码 ----------

func TestMaskUnitEnvValues(t *testing.T) {
	unit := []byte(`[Unit]
Description=magpie gateway

[Service]
Type=simple
ExecStart=/usr/bin/magpie serve --web=0.0.0.0:3430
Environment="PATH=/usr/bin:/bin"
Environment="MAGPIE_WEB_KEY=super-secret-value"
Environment=PLAIN_SECRET=another-one
Environment="A=1" "B=2"
EnvironmentFile=/etc/magpie/env
Restart=on-failure

[Install]
WantedBy=default.target
`)
	out := maskUnitEnvValues(unit)
	for _, must := range []string{
		`Environment="PATH=***"`,
		`Environment="MAGPIE_WEB_KEY=***"`,
		`Environment=PLAIN_SECRET=***`,
		`Environment="A=***" "B=***"`,
		`EnvironmentFile=***`,
		`ExecStart=/usr/bin/magpie serve --web=0.0.0.0:3430`, // 其余行原文
		`Description=magpie gateway`,
	} {
		if !strings.Contains(out, must) {
			t.Fatalf("打码后的 unit 里缺 %q：\n%s", must, out)
		}
	}
	for _, forbidden := range []string{"super-secret-value", "another-one", "/etc/magpie/env", "/usr/bin:/bin"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("打码后的 unit 里还留着 %q：\n%s", forbidden, out)
		}
	}
}

func TestDryRunMasksUnitEnvironmentValues(t *testing.T) {
	const webKey = "magpie-web-key-SECRET-4b2c"
	recipe := serviceRecipe(true)
	recipe.Service.Env = map[string]string{
		"PATH":           stack.ServicePathPlaceholder,
		"MAGPIE_WEB_KEY": webKey,
	}
	h := newHarness(t, func(o *Options) { o.DryRun = true })
	ready := true
	h.r.sdReady = &ready
	h.r.det.Dial = func(string, string, time.Duration) error { return nil }
	if err := h.r.ensureService(context.Background(), recipe); err != nil {
		t.Fatalf("dry-run 不该失败：%v\n%s", err, h.out)
	}
	out := h.out.String()
	if !strings.Contains(out, "MAGPIE_WEB_KEY=***") {
		t.Fatalf("dry-run 的 unit 预览里要能看到键名、值打码：\n%s", out)
	}
	if strings.Contains(out, webKey) {
		t.Fatalf("dry-run 输出里出现了 env 的值明文：\n%s", out)
	}
	if !strings.Contains(out, "ExecStart=") {
		t.Fatalf("其余行（ExecStart 等）要原样保留：\n%s", out)
	}
	// dry-run 不写盘
	if _, err := os.Stat(h.path(".config/systemd/user/magpie.service")); err == nil {
		t.Fatal("dry-run 不该写 unit")
	}

	// 真跑时写进盘里的 unit 必须是**真值**（打码只发生在预览里）。
	real := newHarness(t, nil)
	readyOn := true
	real.r.sdReady = &readyOn
	real.r.det.Dial = func(string, string, time.Duration) error { return nil }
	if err := real.r.ensureService(context.Background(), recipe); err != nil {
		t.Fatalf("真跑失败：%v\n%s", err, real.out)
	}
	body, err := os.ReadFile(real.path(".config/systemd/user/magpie.service"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), webKey) {
		t.Fatalf("落盘的 unit 必须含真值（systemd 要能真的读到）：\n%s", body)
	}
	// 真跑的**屏幕输出**里同样不该出现它（只打印「写 unit 路径」，不打印全文）
	if strings.Contains(real.out.String(), webKey) {
		t.Fatalf("真跑的输出里出现了 env 明文：\n%s", real.out)
	}
}
