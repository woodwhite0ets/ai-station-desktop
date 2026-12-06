package doctor

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"ai-station-desktop/daemon/internal/settings"
	"ai-station-desktop/daemon/internal/toolchain"
)

var fixedNow = time.Date(2026, 12, 6, 21, 4, 11, 0, time.FixedZone("CST", 8*3600))

// fakeInfo 只为 Stat 提供模式位与「是不是目录」。
type fakeInfo struct {
	name string
	mode os.FileMode
}

func (f fakeInfo) Name() string       { return f.name }
func (f fakeInfo) Size() int64        { return 0 }
func (f fakeInfo) Mode() os.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return nil }

const (
	servicesPath = "/etc/ai-station/services.json"
	selftestBin  = "/usr/local/bin/selftest"
)

// fixture 是一台「配好了的 Ubuntu 工作站」：所有探针都能注入。
type fixture struct {
	goos    string
	goarch  string
	read    map[string][]byte
	stat    map[string]os.FileInfo
	paths   map[string]string
	uid     int
	user    string // 真实账户名（os/user 按 uid 查到的）
	envUser string // 环境变量 $USER，可能不可信
	tools   toolchain.Response
	// toolsCached=false 模拟 /api/tools 还没扫过（doctor 必须 skip，不能自己跑）
	toolsCached bool
	// 提权规则：sudoRule=nil 表示生成不出来；sudoList 是 `sudo -n -l` 的假输出。
	sudoRule    *SudoRule
	sudoList    []byte
	sudoListErr error
	cfg         settings.Config
	readCall    int // ReadFile 调用计数（缓存测试用）
}

func baseFixture() *fixture {
	cfg := settings.Defaults()
	cfg.ServicesPath = servicesPath
	cfg.SelftestBin = selftestBin
	cfg.Token = "demo-token" // 基线是「配好了」的机器：回环 + 有 token
	if err := cfg.Validate(); err != nil {
		panic(err)
	}
	agents := []toolchain.Tool{
		{ID: "claude", Category: toolchain.CatAgent, Installed: true},
		{ID: "codex", Category: toolchain.CatAgent, Installed: true},
		{ID: "gemini", Category: toolchain.CatAgent},
		{ID: "opencode", Category: toolchain.CatAgent},
		{ID: "aider", Category: toolchain.CatAgent, Installed: true},
		{ID: "cursor-agent", Category: toolchain.CatAgent},
		{ID: "copilot", Category: toolchain.CatAgent},
		{ID: "qwen", Category: toolchain.CatAgent},
		{ID: "crush", Category: toolchain.CatAgent},
		{ID: "node", Category: toolchain.CatRuntime},
	}
	f := &fixture{
		goos:   "linux",
		goarch: "amd64",
		read: map[string][]byte{
			"/etc/os-release":            []byte("PRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\nID=ubuntu\nID_LIKE=debian\n"),
			"/proc/sys/kernel/osrelease": []byte("6.8.0-45-generic\n"),
			"/proc/version":              []byte("Linux version 6.8.0-45-generic (buildd@lcy02) #45-Ubuntu SMP\n"),
			"/proc/1/cgroup":             []byte("0::/init.scope\n"),
			servicesPath:                 []byte(`{"services":[{"id":"demo","kind":"system","unit":"demo.service","ports":[7777],"desc":"演示"}]}`),
		},
		stat: map[string]os.FileInfo{
			"/run/systemd/system": fakeInfo{name: "system", mode: os.ModeDir | 0o755},
			selftestBin:           fakeInfo{name: "selftest", mode: 0o755},
		},
		paths: map[string]string{
			"systemctl": "/usr/bin/systemctl",
			"curl":      "/usr/bin/curl",
			"docker":    "/usr/bin/docker",
			"node":      "/usr/bin/node",
			"git":       "/usr/bin/git",
		},
		uid:         1000,
		user:        "ubuntu",
		envUser:     "ubuntu",
		tools:       toolchain.Response{Available: true, Items: agents},
		toolsCached: true,
		cfg:         cfg,
		sudoRule: &SudoRule{
			Path:     "/etc/sudoers.d/ai-stationd",
			Content:  sudoFixtureContent,
			SHA256:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Commands: []string{"/usr/bin/apt-get update", "/usr/bin/apt-get install -y curl"},
			Alias:    "AI_STATION_OPS",
		},
		sudoList: []byte("User ubuntu may run the following commands on ubuntu:\n    (root) NOPASSWD: AI_STATION_OPS\n"),
	}
	// 基线是「规则已装且与当前生成一致」：文件可读，内容相同。
	f.read["/etc/sudoers.d/ai-stationd"] = []byte(sudoFixtureContent)
	f.stat["/etc/sudoers.d/ai-stationd"] = fakeInfo{name: "ai-stationd", mode: 0o440}
	return f
}

// sudoFixtureContent 是基线里那份「已装且一致」的规则内容。
const sudoFixtureContent = "# test\nCmnd_Alias AI_STATION_OPS = /usr/bin/apt-get update, /usr/bin/apt-get install -y curl\nubuntu ubuntu = (root) NOPASSWD: AI_STATION_OPS\n"

func (f *fixture) checker() *Checker {
	return &Checker{Cfg: f.cfg, Probes: Probes{
		GOOS:   f.goos,
		GOARCH: f.goarch,
		ReadFile: func(p string) ([]byte, error) {
			f.readCall++
			if b, ok := f.read[p]; ok {
				return b, nil
			}
			return nil, os.ErrNotExist
		},
		Stat: func(p string) (os.FileInfo, error) {
			if fi, ok := f.stat[p]; ok {
				return fi, nil
			}
			return nil, os.ErrNotExist
		},
		LookPath: func(name string) (string, error) {
			if p, ok := f.paths[name]; ok {
				return p, nil
			}
			return "", exec.ErrNotFound
		},
		Geteuid:  func() int { return f.uid },
		Getenv:   func(string) string { return f.envUser },
		Username: func() (string, error) { return f.user, nil },
		CachedTools: func() (toolchain.Response, bool) {
			return f.tools, f.toolsCached
		},
		SudoRule: func() (SudoRule, bool) {
			if f.sudoRule == nil {
				return SudoRule{}, false
			}
			return *f.sudoRule, true
		},
		SudoList: func() ([]byte, error) { return f.sudoList, f.sudoListErr },
		Now:      func() time.Time { return fixedNow },
	}}
}

func findCheck(t *testing.T, res Result, id string) Check {
	t.Helper()
	for _, c := range res.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("结果里没有检查项 %q", id)
	return Check{}
}

func TestChecksTable(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*fixture)
		id         string
		want       Status
		wantDetail string
		wantFixCmd string
		// wantFixSummary 非空时断言 fix.summary 含该片段（sudo 量级提示用）
		wantFixSummary string
		// wantNoFixCmd 断言 fix.command 缺省（散文 hint / 无命令可给）
		wantNoFixCmd bool
	}{
		// platform
		{name: "linux 达标", id: "os", want: StatusOK, wantDetail: "Ubuntu 24.04.1 LTS"},
		{name: "非 linux 不适用 skip", mutate: func(f *fixture) { f.goos = "darwin"; f.goarch = "arm64" },
			id: "os", want: StatusSkip, wantDetail: "本机模式"},
		{name: "systemd 齐全", id: "systemd", want: StatusOK},
		{name: "没有 systemd 目录与 systemctl → skip", mutate: func(f *fixture) {
			delete(f.stat, "/run/systemd/system")
			delete(f.paths, "systemctl")
		}, id: "systemd", want: StatusSkip, wantDetail: "不可判定",
			wantFixCmd: "sudo apt-get install -y systemd", wantFixSummary: "管理员权限"},
		{name: "有目录没 systemctl 也不崩", mutate: func(f *fixture) { delete(f.paths, "systemctl") },
			id: "systemd", want: StatusSkip, wantDetail: "PATH 里没有 systemctl"},
		{name: "容器里没有 systemd 不教装 systemd", mutate: func(f *fixture) {
			f.stat["/.dockerenv"] = fakeInfo{name: ".dockerenv"}
			delete(f.stat, "/run/systemd/system")
			delete(f.paths, "systemctl")
		}, id: "systemd", want: StatusSkip, wantDetail: "不可判定",
			wantFixSummary: "宿主机", wantNoFixCmd: true},
		{name: "不在容器里", id: "container", want: StatusOK},
		{name: "在容器里 warn", mutate: func(f *fixture) { f.stat["/.dockerenv"] = fakeInfo{name: ".dockerenv"} },
			id: "container", want: StatusWarn, wantDetail: "docker"},
		{name: "cgroup 命中 kubepods 也算容器", mutate: func(f *fixture) {
			f.read["/proc/1/cgroup"] = []byte("12:cpuset:/kubepods/burstable/pod123\n")
		}, id: "container", want: StatusWarn, wantDetail: "kubepods"},
		{name: "不是 WSL", id: "wsl", want: StatusOK},
		{name: "WSL 里 warn", mutate: func(f *fixture) {
			f.read["/proc/version"] = []byte("Linux version 5.15.153.1-microsoft-standard-WSL2 (root@x)\n")
		}, id: "wsl", want: StatusWarn, wantDetail: "wsl.conf"},
		{name: "普通用户运行", id: "runtime-user", want: StatusOK, wantDetail: "ubuntu"},
		{name: "$USER 撒谎时按 uid 判定", mutate: func(f *fixture) { f.envUser = "root" },
			id: "runtime-user", want: StatusOK, wantDetail: "以 ubuntu 运行（uid 1000）"},
		{name: "root 运行 warn", mutate: func(f *fixture) { f.uid = 0; f.user = "root" },
			id: "runtime-user", want: StatusWarn, wantDetail: "大面积误报", wantFixCmd: "sudo systemctl edit --full ai-stationd"},

		// deps
		{name: "curl 可用", id: "curl", want: StatusOK},
		{name: "只有 wget 也算可用", mutate: func(f *fixture) {
			delete(f.paths, "curl")
			f.paths["wget"] = "/usr/bin/wget"
		}, id: "curl", want: StatusOK, wantDetail: "wget"},
		{name: "curl 与 wget 都没有 fail", mutate: func(f *fixture) { delete(f.paths, "curl") },
			id: "curl", want: StatusFail, wantFixCmd: "sudo apt-get install -y curl"},
		{name: "docker 装了", id: "docker", want: StatusOK},
		{name: "docker 没装 skip", mutate: func(f *fixture) { delete(f.paths, "docker") },
			id: "docker", want: StatusSkip, wantDetail: "不用容器"},
		{name: "node 装了", id: "node", want: StatusOK},
		{name: "node 没装 warn", mutate: func(f *fixture) { delete(f.paths, "node") },
			id: "node", want: StatusWarn, wantFixCmd: "sudo apt-get install -y nodejs npm"},
		{name: "git 装了", id: "git", want: StatusOK},
		{name: "git 没装 warn", mutate: func(f *fixture) { delete(f.paths, "git") },
			id: "git", want: StatusWarn, wantFixCmd: "sudo apt-get install -y git"},
		{name: "agent 装了 3 个", id: "agent-cli", want: StatusOK, wantDetail: "已装 3 个 AI agent（claude / codex / aider），6 个常见 agent 没装"},
		{name: "一个 agent 都没有 warn", mutate: func(f *fixture) {
			for i := range f.tools.Items {
				f.tools.Items[i].Installed = false
			}
			f.tools.Items[0].Hint = "npm i -g @anthropic-ai/claude-code"
		}, id: "agent-cli", want: StatusWarn, wantFixCmd: "npm i -g @anthropic-ai/claude-code"},
		{name: "工具扫描不可用 skip", mutate: func(f *fixture) {
			f.tools = toolchain.Response{Available: false, Reason: "工具扫描未启用"}
		}, id: "agent-cli", want: StatusSkip, wantDetail: "工具扫描不可用"},
		{name: "没有扫描缓存时 skip（不自己跑）", mutate: func(f *fixture) { f.toolsCached = false },
			id: "agent-cli", want: StatusSkip, wantDetail: "还没有工具扫描结果"},
		{name: "散文 hint 不进 fix.command", mutate: func(f *fixture) {
			for i := range f.tools.Items {
				f.tools.Items[i].Installed = false
			}
			f.tools.Items[0].Hint = "见 Cursor 官方文档"
		}, id: "agent-cli", want: StatusWarn, wantNoFixCmd: true},

		// config
		{name: "回环 + 有 token 达标（同样提醒别只靠来源 IP）", id: "token", want: StatusOK, wantDetail: "第二道门"},
		{name: "回环 + 无 token 只是 warn（反代后 token 是唯一一道门）", mutate: func(f *fixture) { f.cfg.Token = "" },
			id: "token", want: StatusWarn, wantDetail: "反向代理", wantFixCmd: "head -c16 /dev/urandom | base64"},
		{name: "空 host :7777 等同于所有网卡 + 无 token → fail", mutate: func(f *fixture) {
			f.cfg.Addr = ":7777"
			f.cfg.Token = ""
		}, id: "token", want: StatusFail, wantDetail: ":7777", wantFixCmd: "head -c16 /dev/urandom | base64"},
		{name: "[::1] 算回环", mutate: func(f *fixture) {
			f.cfg.Addr = "[::1]:7777"
			f.cfg.Token = ""
		}, id: "token", want: StatusWarn, wantDetail: "[::1]:7777"},
		{name: "0.0.0.0 + 无 token fail（直连 403，反代放行）", mutate: func(f *fixture) {
			f.cfg.Addr = "0.0.0.0:7777"
			f.cfg.Token = ""
		}, id: "token", want: StatusFail, wantDetail: "403", wantFixCmd: "head -c16 /dev/urandom | base64"},
		{name: "0.0.0.0 有 token 达标", mutate: func(f *fixture) {
			f.cfg.Addr = "0.0.0.0:7777"
			f.cfg.Token = "s3cret"
		}, id: "token", want: StatusOK, wantDetail: "别只靠来源 IP"},
		{name: "默认回环监听", id: "listen-addr", want: StatusOK, wantDetail: "127.0.0.1:7777"},
		{name: "监听所有网卡 warn", mutate: func(f *fixture) { f.cfg.Addr = "0.0.0.0:7777" },
			id: "listen-addr", want: StatusWarn, wantDetail: "所有网卡"},
		{name: "监听 :: warn", mutate: func(f *fixture) { f.cfg.Addr = "[::]:7777" },
			id: "listen-addr", want: StatusWarn, wantDetail: "[::]:7777"},
		{name: "清单配好且 1 条", id: "services", want: StatusOK, wantDetail: "1 条服务"},
		{name: "未配置 servicesPath warn", mutate: func(f *fixture) { f.cfg.ServicesPath = "" },
			id: "services", want: StatusWarn, wantDetail: "未配置 servicesPath"},
		{name: "配置文件不存在 warn", mutate: func(f *fixture) { delete(f.read, servicesPath) },
			id: "services", want: StatusWarn, wantDetail: "文件不存在"},
		{name: "清单不是合法 JSON fail", mutate: func(f *fixture) { f.read[servicesPath] = []byte("{oops") },
			id: "services", want: StatusFail, wantDetail: "解析失败"},
		{name: "清单 0 条 warn", mutate: func(f *fixture) { f.read[servicesPath] = []byte(`{"services":[]}`) },
			id: "services", want: StatusWarn, wantDetail: "0 条服务"},
		{name: "自检命令可执行", id: "selftest", want: StatusOK, wantDetail: "参数 --json"},
		{name: "未配置自检命令 skip", mutate: func(f *fixture) { f.cfg.SelftestBin = "" },
			id: "selftest", want: StatusSkip, wantDetail: "内置四项"},
		{name: "自检命令不存在 fail", mutate: func(f *fixture) { delete(f.stat, selftestBin) },
			id: "selftest", want: StatusFail, wantDetail: "文件不存在"},
		{name: "自检命令没执行权限 fail", mutate: func(f *fixture) {
			f.stat[selftestBin] = fakeInfo{name: "selftest", mode: 0o644}
		}, id: "selftest", want: StatusFail, wantDetail: "可执行权限", wantFixCmd: "chmod +x " + selftestBin},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := baseFixture()
			if tc.mutate != nil {
				tc.mutate(f)
			}
			res := f.checker().Run()
			got := findCheck(t, res, tc.id)
			if got.Status != tc.want {
				t.Fatalf("%s status=%q，期望 %q（detail=%s）", tc.id, got.Status, tc.want, got.Detail)
			}
			if tc.wantDetail != "" && !strings.Contains(got.Detail, tc.wantDetail) {
				t.Fatalf("%s detail=%q，应包含 %q", tc.id, got.Detail, tc.wantDetail)
			}
			if got.Detail == "" {
				t.Fatalf("%s 的 detail 不能为空", tc.id)
			}
			if got.Title == "" {
				t.Fatalf("%s 的 title 不能为空", tc.id)
			}
			if tc.wantFixCmd != "" && fixCommand(got.Fix) != tc.wantFixCmd {
				t.Fatalf("%s fix.command=%q，期望 %q", tc.id, fixCommand(got.Fix), tc.wantFixCmd)
			}
			if tc.wantNoFixCmd && fixCommand(got.Fix) != "" {
				t.Fatalf("%s 不该给 fix.command，实际 %q", tc.id, fixCommand(got.Fix))
			}
			if tc.wantFixSummary != "" && (got.Fix == nil || !strings.Contains(got.Fix.Summary, tc.wantFixSummary)) {
				t.Fatalf("%s fix.summary 应含 %q，实际 %q", tc.id, tc.wantFixSummary, fixSummary(got.Fix))
			}
			// fail 项必须告诉用户怎么补（至少一句 summary）
			if got.Status == StatusFail && (got.Fix == nil || got.Fix.Summary == "") {
				t.Fatalf("%s 是 fail，必须给 fix.summary", tc.id)
			}
		})
	}
}

func fixSummary(f *Fix) string {
	if f == nil {
		return ""
	}
	return f.Summary
}

func fixCommand(f *Fix) string {
	if f == nil {
		return ""
	}
	return f.Command
}

// TestChecksAreComplete 守住契约 §10 的 15 条固定 id 与顺序。
func TestChecksAreComplete(t *testing.T) {
	want := []string{
		"os", "systemd", "container", "wsl", "runtime-user",
		"curl", "docker", "node", "git", "agent-cli",
		"token", "listen-addr", "services", "selftest", "sudo-rule",
	}
	res := baseFixture().checker().Run()
	if len(res.Checks) != len(want) {
		t.Fatalf("检查项数=%d，期望 %d", len(res.Checks), len(want))
	}
	for i, id := range want {
		if res.Checks[i].ID != id {
			t.Fatalf("第 %d 项 id=%q，期望 %q", i+1, res.Checks[i].ID, id)
		}
	}
	for _, c := range res.Checks {
		switch c.Group {
		case GroupPlatform, GroupDeps, GroupConfig:
		default:
			t.Fatalf("%s 的 group 非法：%q", c.ID, c.Group)
		}
		if c.Status != StatusOK && c.Status != StatusWarn && c.Status != StatusFail && c.Status != StatusSkip {
			t.Fatalf("%s 的 status 非法：%q", c.ID, c.Status)
		}
		if c.Status == StatusSkip && c.Detail == "" {
			t.Fatalf("%s 是 skip，必须给 detail", c.ID)
		}
	}
}

func TestSummaryAndReady(t *testing.T) {
	// 全部达标：ready 为 true
	f := baseFixture()
	res := f.checker().Run()
	if res.Summary.OK != 15 || res.Summary.Warn != 0 || res.Summary.Fail != 0 || res.Summary.Skip != 0 {
		t.Fatalf("全达标时 summary=%+v，期望 15 ok", res.Summary)
	}
	if !res.Summary.Ready {
		t.Fatalf("全达标时 ready 应为 true")
	}
	if res.GeneratedAt != "2026-12-06T21:04:11+08:00" {
		t.Fatalf("generatedAt=%q", res.GeneratedAt)
	}

	// 只有 warn（node 没装）：ready 仍为 false
	f = baseFixture()
	delete(f.paths, "node")
	res = f.checker().Run()
	if res.Summary.Warn != 1 || res.Summary.Fail != 0 || res.Summary.Ready {
		t.Fatalf("只有 warn 时 summary=%+v，期望 ready=false", res.Summary)
	}

	// 回环 + 无 token 是 warn（不是 ok）：ready 必须为 false
	f = baseFixture()
	f.cfg.Token = ""
	res = f.checker().Run()
	if res.Summary.Warn != 1 || res.Summary.Fail != 0 || res.Summary.Ready {
		t.Fatalf("回环无 token 时 summary=%+v，期望 1 warn、ready=false", res.Summary)
	}

	// 有 fail：ready 为 false，且计数加起来是 14
	f = baseFixture()
	f.cfg.Addr = "0.0.0.0:7777"
	f.cfg.Token = ""
	delete(f.paths, "node")
	res = f.checker().Run()
	if res.Summary.Fail != 1 || res.Summary.Warn != 2 || res.Summary.Ready {
		t.Fatalf("fail=1 时 summary=%+v", res.Summary)
	}
	sum := res.Summary.OK + res.Summary.Warn + res.Summary.Fail + res.Summary.Skip
	if sum != len(res.Checks) {
		t.Fatalf("计数和=%d，检查项=%d", sum, len(res.Checks))
	}
}

func TestCacheTenSeconds(t *testing.T) {
	f := baseFixture()
	c := f.checker()
	first := c.Get()
	second := c.Get()
	if c.ProbeCount() != 1 {
		t.Fatalf("缓存期内探测了 %d 次，期望 1 次", c.ProbeCount())
	}
	if first.GeneratedAt != second.GeneratedAt {
		t.Fatalf("缓存命中时应返回同一份结果：%q vs %q", first.GeneratedAt, second.GeneratedAt)
	}
	// 把缓存时间推回 11 秒前：应当重新探测
	c.mu.Lock()
	c.cacheAt = time.Now().Add(-11 * time.Second)
	c.mu.Unlock()
	third := c.Get()
	if c.ProbeCount() != 2 {
		t.Fatalf("缓存过期后探测次数=%d，期望 2", c.ProbeCount())
	}
	if len(third.Checks) != 15 {
		t.Fatalf("重新探测后检查项=%d", len(third.Checks))
	}

	// Run 强制探测并刷新缓存：紧接着的 Get 不应再探
	_ = c.Run()
	if c.ProbeCount() != 3 {
		t.Fatalf("Run 后探测次数=%d，期望 3", c.ProbeCount())
	}
	_ = c.Get()
	if c.ProbeCount() != 3 {
		t.Fatalf("Run 刷新缓存后 Get 又探了一次：%d", c.ProbeCount())
	}
}

func TestPlatformFields(t *testing.T) {
	f := baseFixture()
	f.stat["/.dockerenv"] = fakeInfo{name: ".dockerenv"}
	f.read["/proc/version"] = []byte("Linux version 6.6.1-microsoft-standard-WSL2\n")
	res := f.checker().Run()
	p := res.Platform
	if p.OS != "linux" || p.Arch != "amd64" || p.Kernel != "6.8.0-45-generic" {
		t.Fatalf("platform=%+v", p)
	}
	if p.Distro != "Ubuntu 24.04.1 LTS" || p.User != "ubuntu" || p.IsRoot {
		t.Fatalf("platform=%+v", p)
	}
	if !p.Systemd || !p.Container || !p.WSL {
		t.Fatalf("platform 布尔位不对：%+v", p)
	}
}

// TestNonLinuxDoesNotCrash：macOS 没有 /proc、没有 systemd，也必须给完整结果。
func TestNonLinuxDoesNotCrash(t *testing.T) {
	f := baseFixture()
	f.goos, f.goarch = "darwin", "arm64"
	f.read = map[string][]byte{}
	f.stat = map[string]os.FileInfo{}
	f.paths = map[string]string{}
	f.tools = toolchain.Response{Available: true, Items: []toolchain.Tool{{ID: "claude", Category: toolchain.CatAgent}}}
	res := f.checker().Run()
	if len(res.Checks) != 15 {
		t.Fatalf("检查项=%d", len(res.Checks))
	}
	if got := findCheck(t, res, "os"); got.Status != StatusSkip {
		t.Fatalf("os=%q", got.Status)
	}
	if got := findCheck(t, res, "systemd"); got.Status != StatusSkip {
		t.Fatalf("systemd=%q", got.Status)
	}
	if got := findCheck(t, res, "wsl"); got.Status != StatusOK {
		t.Fatalf("wsl=%q", got.Status)
	}
	if res.Platform.Kernel != "" || res.Platform.Distro != "" {
		t.Fatalf("探测不到的字段应留空：%+v", res.Platform)
	}
}

func TestFixCommandsFollowDistro(t *testing.T) {
	cases := []struct {
		name    string
		osRel   string
		wantCmd string
	}{
		{"debian 系用 apt-get", "PRETTY_NAME=\"Debian 12\"\nID=debian\n", "sudo apt-get install -y curl"},
		{"ubuntu 走 apt-get", "ID=ubuntu\nID_LIKE=debian\n", "sudo apt-get install -y curl"},
		{"arch 用 pacman", "PRETTY_NAME=\"Arch Linux\"\nID=arch\n", "sudo pacman -S --needed curl"},
		{"fedora 用 dnf", "PRETTY_NAME=\"Fedora 41\"\nID=fedora\n", "sudo dnf install -y curl"},
		{"未知发行版只给说明", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := baseFixture()
			if tc.osRel == "" {
				delete(f.read, "/etc/os-release")
			} else {
				f.read["/etc/os-release"] = []byte(tc.osRel)
			}
			delete(f.paths, "curl")
			res := f.checker().Run()
			got := findCheck(t, res, "curl")
			if got.Status != StatusFail {
				t.Fatalf("status=%q", got.Status)
			}
			if got.Fix == nil || got.Fix.Summary == "" {
				t.Fatalf("fail 项必须给 fix.summary")
			}
			if got.Fix.Command != tc.wantCmd {
				t.Fatalf("command=%q，期望 %q", got.Fix.Command, tc.wantCmd)
			}
			if tc.wantCmd != "" && !strings.Contains(got.Fix.Summary, "管理员权限") {
				t.Fatalf("带 sudo 的命令必须在 summary 里点明量级：%q", got.Fix.Summary)
			}
			if tc.wantCmd == "" && strings.Contains(got.Fix.Summary, "管理员权限") {
				t.Fatalf("没有命令时不该提管理员权限：%q", got.Fix.Summary)
			}
		})
	}
}

func TestClassifyHost(t *testing.T) {
	cases := []struct {
		host      string
		loop, all bool
	}{
		{"127.0.0.1", true, false},
		{"::1", true, false},
		{"localhost", true, false},
		{"", false, true},
		{"0.0.0.0", false, true},
		{"::", false, true},
		{"10.0.0.10", false, false},
		{"workstation.local", false, false},
	}
	for _, tc := range cases {
		loop, all := classifyHost(tc.host)
		if loop != tc.loop || all != tc.all {
			t.Fatalf("classifyHost(%q)=%v,%v 期望 %v,%v", tc.host, loop, all, tc.loop, tc.all)
		}
	}
}

// TestSudoRuleCheck 守住第 15 条（提权规则）的四态与 code：
// 没装 → skip，装好 → ok，更宽/过期 → warn 并列出多出来的部分。
func TestSudoRuleCheck(t *testing.T) {
	const path = "/etc/sudoers.d/ai-stationd"
	pwErr := errors.New("exit status 1")
	pwOut := []byte("sudo: a password is required\n")

	cases := []struct {
		name       string
		mutate     func(*fixture)
		want       Status
		wantCode   string
		wantDetail string
		wantNot    string
		wantFix    bool
	}{
		{name: "文件可读且与当前生成一致 → ok", want: StatusOK, wantCode: "installed", wantDetail: "与当前生成一致"},
		{name: "文件可读但内容被改过 → warn(stale)", mutate: func(f *fixture) {
			f.read[path] = []byte("# 用户手改过\nCmnd_Alias AI_STATION_OPS = /usr/bin/apt-get update\nubuntu ubuntu = (root) NOPASSWD: AI_STATION_OPS\n")
		}, want: StatusWarn, wantCode: "stale", wantDetail: "内容与当前生成的不同"},
		{name: "sudo -l 里只有我们那条别名 → ok", mutate: func(f *fixture) {
			delete(f.read, path) // 0440 root:root 时读不到，只能靠 sudo -l
			f.sudoList = []byte("User ubuntu may run the following commands on ubuntu:\n    (root) NOPASSWD: AI_STATION_OPS\n")
		}, want: StatusOK, wantCode: "installed", wantDetail: "只允许 2 条固定命令"},
		// 整机免密：本前提不存在 → skip（不压 ready），但 code 仍是 wider，避免动作目录把它当「已装」。
		{name: "整机免密 → skip(wider) + Fix", mutate: func(f *fixture) {
			delete(f.read, path)
			f.sudoList = []byte("User ubuntu may run the following commands on ubuntu:\n    (root) NOPASSWD: ALL\n")
		}, want: StatusSkip, wantCode: "wider", wantDetail: "整机免密 root", wantFix: true},
		{name: "规则更宽（通配）→ warn(wider) + Fix", mutate: func(f *fixture) {
			delete(f.read, path)
			f.sudoList = []byte("User ubuntu may run the following commands on ubuntu:\n    (root) NOPASSWD: /usr/bin/apt-get *\n")
		}, want: StatusWarn, wantCode: "wider", wantDetail: "更宽", wantFix: true},
		{name: "展开成同样的命令 → ok", mutate: func(f *fixture) {
			delete(f.read, path)
			f.sudoList = []byte("User ubuntu may run the following commands on ubuntu:\n" +
				"    (root) NOPASSWD: /usr/bin/apt-get update, /usr/bin/apt-get install -y curl\n")
		}, want: StatusOK, wantCode: "installed"},
		// 同一行里多了命令 = 我们这条规则本身更宽 → stale（重新生成能修，enable.privileged 仍可用）。
		{name: "我们这条规则里多了命令 → warn(stale) 且列出来", mutate: func(f *fixture) {
			delete(f.read, path)
			f.sudoList = []byte("User ubuntu may run the following commands on ubuntu:\n" +
				"    (root) NOPASSWD: /usr/bin/apt-get update, /usr/bin/apt-get install -y curl, /bin/bash\n")
		}, want: StatusWarn, wantCode: "stale", wantDetail: "/bin/bash", wantFix: true},
		// 机器上另有一条**无关**的免密规则：不能把我们的规则判成 wider，也不能把
		// enable.privileged 藏起来（没有我们的规则 → missing）。
		{name: "只有无关免密条目 → skip(missing)，不是 wider", mutate: func(f *fixture) {
			delete(f.read, path)
			delete(f.stat, path) // 我们的规则没装
			f.sudoList = []byte("User ubuntu may run the following commands on ubuntu:\n" +
				"    (root) NOPASSWD: /usr/bin/systemctl restart nginx\n")
		}, want: StatusSkip, wantCode: "missing", wantDetail: "与本规则无关"},
		{name: "没装规则（sudo 要密码）→ skip(missing)", mutate: func(f *fixture) {
			delete(f.read, path)
			delete(f.stat, path)
			f.sudoList, f.sudoListErr = pwOut, pwErr
		}, want: StatusSkip, wantCode: "missing", wantDetail: "enable.privileged"},
		{name: "文件在但 sudo -n 仍要密码 → warn(stale)", mutate: func(f *fixture) {
			delete(f.read, path)
			f.sudoList, f.sudoListErr = pwOut, pwErr
		}, want: StatusWarn, wantCode: "stale", wantDetail: "看不到生效的 NOPASSWD 规则"},
		{name: "生成不出规则 → skip(missing)", mutate: func(f *fixture) {
			f.sudoRule = nil
		}, want: StatusSkip, wantCode: "missing", wantDetail: "生成不出提权规则"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := baseFixture()
			if tc.mutate != nil {
				tc.mutate(f)
			}
			got := findCheck(t, f.checker().Run(), "sudo-rule")
			if got.Status != tc.want {
				t.Fatalf("status=%q，期望 %q（detail=%q）", got.Status, tc.want, got.Detail)
			}
			if got.Code != tc.wantCode {
				t.Fatalf("code=%q，期望 %q（detail=%q）", got.Code, tc.wantCode, got.Detail)
			}
			if tc.wantDetail != "" && !strings.Contains(got.Detail, tc.wantDetail) {
				t.Fatalf("detail=%q，应包含 %q", got.Detail, tc.wantDetail)
			}
			if got.Detail == "" {
				t.Fatal("detail 不能为空")
			}
			if tc.wantFix && (got.Fix == nil || got.Fix.Summary == "") {
				t.Fatalf("%s 必须给 fix.summary（否则用户看着一个修不掉的 warn）", tc.name)
			}
		})
	}
}

// 没接上 sudo 探针时必须 skip，绝不真跑 sudo（测试默认就是这个状态）。
func TestSudoRuleWithoutProbes(t *testing.T) {
	cfg := settings.Defaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	c := &Checker{Cfg: cfg, Probes: Probes{
		GOOS: "linux", GOARCH: "amd64",
		ReadFile: func(string) ([]byte, error) { return nil, os.ErrNotExist },
		Stat:     func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Geteuid:  func() int { return 1000 },
		Getenv:   func(string) string { return "tester" },
		Username: func() (string, error) { return "tester", nil },
		Now:      func() time.Time { return fixedNow },
	}}
	got := findCheck(t, c.Run(), "sudo-rule")
	if got.Status != StatusSkip || got.Code != "missing" {
		t.Fatalf("没有探针时应 skip/missing，实际 %+v", got)
	}
}

// realSudoListWrapped 是**本机真实 `sudo -n -l` 输出**（只把用户名/主机名替换掉，
// sudo 的折行位置、缩进、标点全部保持原样）。它证明：长命令列表一定折行。
const realSudoListWrapped = `匹配 builder 上 builder 的默认条目：
    secure_path=/usr/local/sbin\:/usr/local/bin\:/usr/bin, passwd_tries=10,
    timestamp_timeout=10

builder Runas 和命令特定的默认值：
    Defaults!/usr/bin/visudo env_keep+="SUDO_EDITOR EDITOR VISUAL"

用户 builder 可以在 builder 上运行以下命令：
    (ALL) ALL
    (ALL) NOPASSWD: ALL
    (ALL) !/usr/bin/asdcontrol
    (root) NOPASSWD: /usr/bin/asdcontrol ^--detect (/dev/(usb/)?hiddev[0-9]+)(
        /dev/(usb/)?hiddev[0-9]+)*$, /usr/bin/asdcontrol
        ^/dev/(usb/)?hiddev[0-9]+$, /usr/bin/asdcontrol
        ^/dev/(usb/)?hiddev[0-9]+ -- [+-]?[0-9]{1,3}%$
    (root) NOPASSWD: /usr/bin/omarchy-dns Cloudflare, /usr/bin/omarchy-dns
        Google, /usr/bin/omarchy-dns DHCP
    (root) NOPASSWD: /usr/bin/omarchy-locale-generate ar,
        /usr/bin/omarchy-locale-generate bg, /usr/bin/omarchy-locale-generate
        bn, /usr/bin/omarchy-locale-generate ca,
        /usr/bin/omarchy-locale-generate cs, /usr/bin/omarchy-locale-generate
        da, /usr/bin/omarchy-locale-generate de,
        /usr/bin/omarchy-locale-generate el, /usr/bin/omarchy-locale-generate
        en, /usr/bin/omarchy-locale-generate es-MX,
        /usr/bin/omarchy-locale-generate et, /usr/bin/omarchy-locale-generate
        fa, /usr/bin/omarchy-locale-generate fi,$
    (root) NOPASSWD: /usr/bin/omarchy-theme-set-browser-policy [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]
    (root) NOPASSWD: /usr/bin/timedatectl ^set-timezone [A-Za-z0-9_+][A-Za-z0-9_+.-]*(/[A-Za-z0-9_+][A-Za-z0-9_+.-]*)*$
`

// ourRuleWrapped 是**我们那份规则被 sudo 折行后**的样子（14 条命令，必然折成多行，
// 折点落在参数中间，和真实输出一致）。
const ourRuleWrapped = `User builder may run the following commands on builder:
    (root) NOPASSWD: /usr/bin/apt-get update, /usr/bin/apt-get install -y curl, /usr/bin/apt-get
        install -y nodejs npm, /usr/bin/apt-get install -y git, /usr/bin/systemctl
        daemon-reload, /usr/bin/systemctl enable --now ai-stationd.service
`

// 折行还原：真实输出里我们那批命令折成多行，也必须解析出全部 6 条（复审 B11 的回归）。
func TestSudoRuleParsesWrappedOutput(t *testing.T) {
	wantCmds := []string{
		"/usr/bin/apt-get update",
		"/usr/bin/apt-get install -y curl",
		"/usr/bin/apt-get install -y nodejs npm",
		"/usr/bin/apt-get install -y git",
		"/usr/bin/systemctl daemon-reload",
		"/usr/bin/systemctl enable --now ai-stationd.service",
	}

	// 1) 解析器本身：折行的命令列表要还原成 6 条。
	grant := parseSudoGrant(ourRuleWrapped, "AI_STATION_OPS")
	if strings.Join(grant.commands, " | ") != strings.Join(wantCmds, " | ") {
		t.Fatalf("折行还原失败：\n解析出 %v\n期望   %v", grant.commands, wantCmds)
	}

	// 2) 端到端：文件读不到（0440 root:root），只能靠 sudo -l；折行也必须判成 ok/installed。
	f := baseFixture()
	f.read = map[string][]byte{"/etc/os-release": []byte("ID=ubuntu\nID_LIKE=debian\n")}
	f.stat = map[string]os.FileInfo{"/run/systemd/system": fakeInfo{name: "system", mode: os.ModeDir | 0o755}}
	f.sudoRule = &SudoRule{
		Path:     "/etc/sudoers.d/ai-stationd",
		Content:  sudoFixtureContent,
		SHA256:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Commands: wantCmds,
		Alias:    "AI_STATION_OPS",
	}
	f.sudoList, f.sudoListErr = []byte(ourRuleWrapped), nil
	got := findCheck(t, f.checker().Run(), "sudo-rule")
	if got.Status != StatusOK || got.Code != "installed" {
		t.Fatalf("折行的「已装好」被判成 %q/%q（detail=%q）", got.Status, got.Code, got.Detail)
	}

	// 3) 真实折行输出（含整机免密）：不能崩，且必须认出 NOPASSWD: ALL → skip/wider。
	f2 := baseFixture()
	delete(f2.read, "/etc/sudoers.d/ai-stationd")
	f2.sudoList, f2.sudoListErr = []byte(realSudoListWrapped), nil
	got2 := findCheck(t, f2.checker().Run(), "sudo-rule")
	if got2.Code != "wider" {
		t.Fatalf("真实折行输出应判 wider，实际 %q/%q（detail=%q）", got2.Status, got2.Code, got2.Detail)
	}
	if got2.Status != StatusSkip {
		t.Fatalf("整机免密应当是 skip（不压 ready），实际 %q", got2.Status)
	}
	if got2.Fix == nil || got2.Fix.Summary == "" {
		t.Fatal("整机免密也必须给 fix.summary")
	}
}

// joinSudoLines 的边界：不同缩进、无缩进、纯空行。
func TestJoinSudoLines(t *testing.T) {
	out := "header\n" +
		"    (root) NOPASSWD: /a, /b,\n" + // 4 空格 + 以逗号结尾
		"    /c\n" + // 4 空格的兜底续行
		"        /d\n" + // 8 空格续行
		"    (ALL) ALL\n" + // 新条目
		"\n" +
		"        /e\n" // 8 空格续行（跟在 (ALL) ALL 后面）
	got := joinSudoLines(out)
	if len(got) != 3 {
		t.Fatalf("逻辑行数=%d，期望 3：%q", len(got), got)
	}
	if !strings.Contains(got[1], "/b, /c /d") {
		t.Fatalf("续行没有合并：%q", got[1])
	}
	if got[2] != "    (ALL) ALL /e" {
		t.Fatalf("第二条=%q", got[2])
	}
}
