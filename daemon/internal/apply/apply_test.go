package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ai-station-desktop/daemon/internal/manifest"
	"ai-station-desktop/daemon/internal/stack"
)

// ---------- json-merge ----------

func TestMergeJSONOnlyTouchesPointedKeys(t *testing.T) {
	old := []byte(`{
  "theme": "dark",
  "num": 1000000,
  "env": {"SOME_OTHER_KEY": "keep-me"},
  "permissions": {"allow": ["Bash(ls:*)"]}
}
`)
	out, changed, err := mergeJSON(old, map[string]string{
		"env.ANTHROPIC_BASE_URL":   "http://127.0.0.1:3425",
		"env.ANTHROPIC_AUTH_TOKEN": "sk-xxx",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("应当报告有改动")
	}
	var got map[string]any
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.UseNumber()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("输出必须是合法 JSON：%v\n%s", err, out)
	}
	// 点名的两个键到位
	env := got["env"].(map[string]any)
	if env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:3425" || env["ANTHROPIC_AUTH_TOKEN"] != "sk-xxx" {
		t.Fatalf("点名的键没写对：%+v", env)
	}
	// 未点名的键与值一字不差
	if env["SOME_OTHER_KEY"] != "keep-me" {
		t.Fatalf("未点名的键被改了：%+v", env)
	}
	if got["theme"] != "dark" {
		t.Fatalf("theme 被改了：%v", got["theme"])
	}
	if n, ok := got["num"].(json.Number); !ok || n.String() != "1000000" {
		t.Fatalf("数字被改写成别的形态了：%#v", got["num"])
	}
	perms, ok := got["permissions"].(map[string]any)
	if !ok {
		t.Fatalf("permissions 丢了：%#v", got["permissions"])
	}
	if allow, ok := perms["allow"].([]any); !ok || len(allow) != 1 {
		t.Fatalf("permissions.allow 丢了：%#v", perms["allow"])
	}
}

func TestMergeJSONIsIdempotent(t *testing.T) {
	old := []byte(`{"env": {"A": "1"}}`)
	out, changed, err := mergeJSON(old, map[string]string{"env.A": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatalf("已是目标值时不该报告改动：%s", out)
	}
	if !bytes.Equal(out, old) {
		t.Fatalf("已是目标值时不该产生新内容：%q", out)
	}
}

func TestMergeJSONRejectsBrokenJSONWithLine(t *testing.T) {
	old := []byte("{\n  \"a\": 1,\n  \"b\": 2,\n}\n") // 尾逗号：契约明确不接受
	_, _, err := mergeJSON(old, map[string]string{"a": "2"})
	if err == nil {
		t.Fatal("尾逗号必须算解析失败")
	}
	if !strings.Contains(err.Error(), "第") || !strings.Contains(err.Error(), "行") {
		t.Fatalf("错误里要指出行号：%v", err)
	}
}

func TestMergeJSONRefusesScalarIntermediate(t *testing.T) {
	old := []byte(`{"env": "not-an-object"}`)
	if _, _, err := mergeJSON(old, map[string]string{"env.A": "1"}); err == nil {
		t.Fatal("中间节点是标量时要停手，不猜怎么合并")
	}
}

// ---------- env-append ----------

func TestMergeEnvAppendKeepsExistingLinesAndIsIdempotent(t *testing.T) {
	old := []byte("# 注释保留\nOTHER=1\n")
	out, changed, err := mergeEnvAppend(old, map[string]string{"GEMINI_API_KEY": "sk-1", "GOOGLE_GEMINI_BASE_URL": "http://x"})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("应当追加两行")
	}
	want := "# 注释保留\nOTHER=1\nGEMINI_API_KEY=sk-1\nGOOGLE_GEMINI_BASE_URL=http://x\n"
	if string(out) != want {
		t.Fatalf("追加结果不对：\n%q\n期望\n%q", out, want)
	}
	out2, changed2, err := mergeEnvAppend(out, map[string]string{"GEMINI_API_KEY": "sk-1", "GOOGLE_GEMINI_BASE_URL": "http://x"})
	if err != nil {
		t.Fatal(err)
	}
	if changed2 || !bytes.Equal(out2, out) {
		t.Fatal("值已相同时必须幂等（不写、不备份）")
	}
}

func TestMergeEnvAppendRefusesConflict(t *testing.T) {
	old := []byte("GEMINI_API_KEY=user-value\n")
	_, _, err := mergeEnvAppend(old, map[string]string{"GEMINI_API_KEY": "sk-new"})
	if err == nil {
		t.Fatal("同名键值不同必须报冲突停手（不静默改用户的环境变量）")
	}
	if !strings.Contains(err.Error(), "GEMINI_API_KEY") {
		t.Fatalf("冲突要说清是哪个键：%v", err)
	}
}

// ---------- toml / yaml：文本级合并 ----------

func TestMergeTOMLKeepsCommentsAndOtherLines(t *testing.T) {
	old := []byte(`# 我的配置
model = "gpt-5"

[profiles.fast]
model = "cheap"
`)
	out, changed, err := mergeFlatText(old, map[string]string{
		"openai_base_url": "http://127.0.0.1:3425/backend-api/codex",
		"model_provider":  "magpie",
	}, formatTOML)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("应当有改动")
	}
	text := string(out)
	if !strings.Contains(text, "# 我的配置") {
		t.Fatalf("注释必须保留：\n%s", text)
	}
	if !strings.Contains(text, `[profiles.fast]`) || !strings.Contains(text, `model = "cheap"`) {
		t.Fatalf("表里的内容必须保留：\n%s", text)
	}
	if !strings.Contains(text, `openai_base_url = "http://127.0.0.1:3425/backend-api/codex"`) {
		t.Fatalf("新键必须写成合法 TOML（带引号）：\n%s", text)
	}
	// 新键必须落在第一个 [table] 之前（写在表后面就变成那个表的键了）
	if strings.Index(text, "openai_base_url") > strings.Index(text, "[profiles.fast]") {
		t.Fatalf("顶层键必须写在表头之前：\n%s", text)
	}
}

func TestMergeYAMLUpdatesOnlyPointedKey(t *testing.T) {
	old := []byte("openai-api-base: http://old/v1\nopenai-api-key: old-key\n# 保留这行\n")
	out, changed, err := mergeFlatText(old, map[string]string{"openai-api-base": "http://127.0.0.1:3425/v1"}, formatYAML)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("应当有改动")
	}
	lines := strings.Split(string(out), "\n")
	if lines[0] != "openai-api-base: http://127.0.0.1:3425/v1" {
		t.Fatalf("第一行没改成目标值：%q", lines[0])
	}
	if lines[1] != "openai-api-key: old-key" {
		t.Fatalf("未点名的键被改了：%q", lines[1])
	}
	if !strings.Contains(string(out), "# 保留这行") {
		t.Fatalf("注释必须保留：\n%s", out)
	}
}

func TestMergeYAMLRefusesNestedBlock(t *testing.T) {
	old := []byte("provider:\n  base: http://old\n")
	_, _, err := mergeFlatText(old, map[string]string{"provider": "magpie"}, formatYAML)
	if err == nil {
		t.Fatal("键下面是嵌套块时必须停手（改了就变成孤儿块）")
	}
	if !strings.Contains(err.Error(), "第 1 行") {
		t.Fatalf("错误里要指出行号：%v", err)
	}
}

func TestMergeTOMLRefusesDuplicateKey(t *testing.T) {
	old := []byte("model = \"a\"\nmodel = \"b\"\n")
	if _, _, err := mergeFlatText(old, map[string]string{"model": "c"}, formatTOML); err == nil {
		t.Fatal("同名键出现两次时必须停手")
	}
}

func TestMergeFlatTextRefusesWrongFormat(t *testing.T) {
	if _, _, err := mergeFlatText([]byte("这不是 toml\n"), map[string]string{"a": "1"}, formatTOML); err == nil {
		t.Fatal("看不出是 TOML 时必须停手，不往陌生文件里追加")
	}
}

func TestMergeFlatTextCreatesWhenEmpty(t *testing.T) {
	out, changed, err := mergeFlatText(nil, map[string]string{"a": "1", "b": "2"}, formatTOML)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("空文件应当被创建内容")
	}
	if strings.TrimSpace(string(out)) != "a = \"1\"\nb = \"2\"" {
		t.Fatalf("空文件的初始内容不对：\n%s", out)
	}
}

// ---------- unit 渲染 ----------

func TestRenderUnitReplacesPathAndKeepsEnableOutOfUnit(t *testing.T) {
	recipe := &stack.Recipe{
		ID:    "magpie",
		Title: "模型网关",
		Service: &stack.ServiceSpec{
			Manager: stack.ServiceSystemdUser,
			Unit:    "magpie",
			Exec:    "~/.local/bin/magpie",
			Args:    []string{"serve", "--web=0.0.0.0:3430"},
			Env:     map[string]string{"PATH": stack.ServicePathPlaceholder},
			Enable:  true,
		},
	}
	got := string(RenderUnit(recipe, "/home/u/.local/bin/magpie", recipe.Service.Args, "/usr/bin:/bin"))
	if !strings.Contains(got, "ExecStart=/home/u/.local/bin/magpie serve --web=0.0.0.0:3430") {
		t.Fatalf("ExecStart 不对：\n%s", got)
	}
	if !strings.Contains(got, `Environment="PATH=/usr/bin:/bin"`) {
		t.Fatalf("PATH 必须用装配时的值：\n%s", got)
	}
	if strings.Contains(got, stack.ServicePathPlaceholder) {
		t.Fatalf("占位符必须被替换掉：\n%s", got)
	}
	if strings.Contains(got, "enable") {
		t.Fatalf("enable 是装配动作，不是 unit 内容：\n%s", got)
	}
	if !strings.Contains(got, "WantedBy=default.target") {
		t.Fatalf("user unit 必须 WantedBy=default.target：\n%s", got)
	}
}

func TestRenderArgsReplacesLANAddressAndFallsBack(t *testing.T) {
	r := &runner{lanAddr: "192.168.1.106", lanFallback: false}
	svc := &stack.ServiceSpec{Args: []string{"serve", "--pairing-address", stack.ServiceLANAddressPlaceholder}}
	args, err := r.renderArgs(svc)
	if err != nil {
		t.Fatal(err)
	}
	if args[2] != "192.168.1.106" {
		t.Fatalf("占位符没被替换：%v", args)
	}
	r2 := &runner{lanAddr: "127.0.0.1", lanFallback: true}
	args2, _ := r2.renderArgs(svc)
	if args2[2] != "127.0.0.1" {
		t.Fatalf("取不到局域网地址时应当退到 127.0.0.1：%v", args2)
	}
}

func TestDiffTextShowsBothSides(t *testing.T) {
	diff := diffText([]byte("a\nb\n"), []byte("a\nc\n"))
	if !strings.Contains(diff, "-b") || !strings.Contains(diff, "+c") || !strings.Contains(diff, " a") {
		t.Fatalf("差异要能看懂：\n%s", diff)
	}
}

// ---------- 网关 key 读取 ----------

func writeCallerKeys(t *testing.T, home string, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(home, ".config", "magpie", "caller-keys.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolveGatewayPicksLANEntry(t *testing.T) {
	home := t.TempDir()
	writeCallerKeys(t, home, `[{"id":"k2","name":"local","lan":false,"secret":"sk-local"},
	                            {"id":"k1","name":"lan","lan":true,"secret":"sk-lan"}]`, 0o600)
	r := &runner{home: home}
	gw, err := r.resolveGateway(nil)
	if err != nil {
		t.Fatal(err)
	}
	if gw.Key != "sk-lan" {
		t.Fatalf("应当优先取 lan:true 的条目，实际 %q", gw.Key)
	}
	if gw.BaseURL != gatewayDefaultBaseURL {
		t.Fatalf("baseUrl 不对：%q", gw.BaseURL)
	}
}

func TestResolveGatewayRefusesLoosePermissions(t *testing.T) {
	home := t.TempDir()
	writeCallerKeys(t, home, `[{"id":"k1","lan":true,"secret":"sk-lan"}]`, 0o644)
	r := &runner{home: home}
	if _, err := r.resolveGateway(nil); err == nil {
		t.Fatal("权限不是 0600 时必须停手（不读内容、不降级）")
	}
}

func TestResolveGatewayWithoutUsableEntryFails(t *testing.T) {
	home := t.TempDir()
	writeCallerKeys(t, home, `[{"id":"k1","lan":true,"secret":""}]`, 0o600)
	r := &runner{home: home}
	if _, err := r.resolveGateway(nil); err == nil {
		t.Fatal("一条可用条目都没有时必须报错")
	}
}

// ---------- 服务清单合并 ----------

func TestMergeServicesKeepsOtherEntries(t *testing.T) {
	existing := []manifest.Service{
		{ID: "ssh", Kind: "system", Unit: "ssh.service"},
		{ID: "orca", Kind: "user", Unit: "old-orca.service"},
	}
	add := []manifest.Service{{ID: "orca", Kind: "user", Unit: "orca-serve.service"}, {ID: "magpie", Kind: "user", Unit: "magpie.service"}}
	merged := mergeServices(existing, add)
	if len(merged) != 3 {
		t.Fatalf("合并后应当三条：%+v", merged)
	}
	if merged[0].ID != "ssh" {
		t.Fatalf("用户已有条目的顺序必须保留：%+v", merged)
	}
	if merged[1].Unit != "orca-serve.service" {
		t.Fatalf("同 id 应当被我们这条替换：%+v", merged[1])
	}
	if merged[2].ID != "magpie" {
		t.Fatalf("新条目追加在后面：%+v", merged)
	}
}

func TestProbeOfPrefersHTTP(t *testing.T) {
	p := probeOf([]stack.Check{
		{Kind: "tcp", Port: 6768},
		{Kind: "http", URL: "http://127.0.0.1:6768/", ExpectStatus: 200, BodyContains: "ok"},
	})
	if p == nil || p.Type != "http" || p.Expect == nil || p.Expect.Status != 200 {
		t.Fatalf("http 判据应当变成 http 探针：%+v", p)
	}
	p2 := probeOf([]stack.Check{{Kind: "tcp", Port: 3430}})
	if p2 == nil || p2.Type != "tcp" || p2.HostPort != "127.0.0.1:3430" {
		t.Fatalf("tcp 判据应当变成 tcp 探针：%+v", p2)
	}
	if probeOf([]stack.Check{{Kind: "path", Path: "/tmp"}}) != nil {
		t.Fatal("没有 http/tcp 判据时不生成探针")
	}
}

// ---------- 状态与 dry-run ----------

func TestDryRunCreatesNothing(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, ".local", "state", "ai-station")
	out := &bytes.Buffer{}
	opt := Options{
		Stack:    "orca",
		DryRun:   true,
		Out:      out,
		Err:      out,
		Home:     home,
		PathEnv:  "/usr/bin:/bin",
		LANAddr:  "192.168.1.5",
		StateDir: stateDir,
		Detector: fakeDetector(true),
		Runner: func(ctx context.Context, argv []string) (int, []byte, error) {
			// dry-run 里任何一条 argv 真被执行都算错（systemctl 探测除外：它是只读的）。
			if argv[0] != "systemctl" && argv[0] != "docker" {
				t.Fatalf("dry-run 不该执行：%v", argv)
			}
			return 0, nil, nil
		},
	}
	res, err := Run(context.Background(), opt)
	if err != nil {
		t.Fatalf("dry-run 不该失败：%v", err)
	}
	if res.Failed != "" {
		t.Fatalf("dry-run 不该判失败：%s", res.Failed)
	}
	// 演练不写状态、不写日志、不建目录
	for _, p := range []string{stateDir, filepath.Join(home, ".local", "bin"), filepath.Join(home, ".config", "systemd")} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("dry-run 不该创建 %s", p)
		}
	}
	if !strings.Contains(out.String(), "演练") {
		t.Fatalf("输出要说明这是演练：\n%s", out.String())
	}
}

func TestOnlyBringsDependencyClosure(t *testing.T) {
	// 用一份自己的配方目录造出「依赖」：probe 依赖 kb。默认档里的三件互相不依赖，
	// 所以这一步必须换一份数据来验，不能靠默认档碰运气。
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "probe.json"), `{
  "schemaVersion": 1, "id": "probe", "title": "依赖 kb 的组件", "kind": "paths",
  "sizeMB": 0, "ports": [], "dependsOn": ["kb"],
  "detect": {"dir": "~/probe"},
  "install": [{"installer": "paths", "paths": ["~/probe"]}],
  "verify": [{"kind": "path", "path": "~/probe"}]
}`)
	writeFile(t, filepath.Join(dir, "stacks", "only.json"), `{
  "schemaVersion": 1, "id": "only", "title": "只有 probe", "desc": "",
  "components": [{"id": "probe", "role": "required"}]
}`)
	set, err := stack.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := set.BuildPlan("only")
	if err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	r := &runner{opt: Options{Only: []string{"probe"}}, out: out, errw: &bytes.Buffer{}, state: &State{}, set: set, plan: plan}
	if err := r.selectOnly(); err != nil {
		t.Fatal(err)
	}
	if !r.selected["probe"] || !r.selected["kb"] {
		t.Fatalf("点名组件与它的必需依赖都要选中：%+v", r.selected)
	}
	if !strings.Contains(out.String(), "额外包含必需的依赖") {
		t.Fatalf("要说明补了依赖：%s", out.String())
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSelectOnlyRejectsUnknownID(t *testing.T) {
	r := &runner{opt: Options{Only: []string{"nope"}}, out: &bytes.Buffer{}, errw: &bytes.Buffer{}, state: &State{}}
	set, err := stack.Load()
	if err != nil {
		t.Fatal(err)
	}
	r.set = set
	if _, err := set.BuildPlan("orca"); err != nil {
		t.Fatal(err)
	}
	if err := r.selectOnly(); err == nil {
		t.Fatal("--only 指到不存在的组件必须是用例错误")
	}
}

func TestNonTTYWithoutYesIsUsageError(t *testing.T) {
	_, err := Run(context.Background(), Options{Stack: "orca", Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
	if err == nil {
		t.Fatal("非 tty 且没有 --yes 必须是用例错误")
	}
	var ue *UsageError
	if !asUsage(err, &ue) {
		t.Fatalf("错误类型要能映射成退出码 2：%v", err)
	}
}

func asUsage(err error, target **UsageError) bool {
	ue, ok := err.(*UsageError)
	if ok {
		*target = ue
	}
	return ok
}

// fakeDetector 造一台「什么都装好了」的机器：探测全程只读，dry-run 不该写出任何东西。
func fakeDetector(installed bool) *stack.Detector {
	return &stack.Detector{
		LookPath: func(string) (string, error) {
			if installed {
				return "/home/u/.local/bin/x", nil
			}
			return "", os.ErrNotExist
		},
		Stat: func(string) error {
			if installed {
				return nil
			}
			return os.ErrNotExist
		},
		ListDir: func(string) ([]string, error) {
			if installed {
				return []string{"README.md"}, nil
			}
			return nil, os.ErrNotExist
		},
		Dial: func(string, string, time.Duration) error {
			if installed {
				return nil
			}
			return os.ErrDeadlineExceeded
		},
		Run: func(ctx context.Context, name string, args ...string) (string, error) {
			return "active", nil
		},
		Home: "/home/u",
	}
}

// ---------- toml / yaml：逐字保留（注释 / 缩进 / 空行 / 表） ----------

// TestMergeFlatTextKeepsEveryOtherLineByteIdentical 是「只改点名的键」这句话的直接证据：
// 除了被替换的那一行与被插入的新行，其余每一行都必须**逐字节**留在原位。
func TestMergeFlatTextKeepsEveryOtherLineByteIdentical(t *testing.T) {
	cases := []struct {
		name   string
		format textFormat
		old    string
		target string // 这次要改的键（文件里已经存在的那一个）
		want   string
	}{
		{
			name:   "toml 有注释/空行/缩进的多行数组/表",
			format: formatTOML,
			old: "# 顶部注释（要保留）\n" +
				"model = \"gpt-5\"\n" +
				"items = [\n" +
				"  1,\n" +
				"  2,\n" +
				"]\n" +
				"\n" +
				"# 表前注释\n" +
				"[profiles.fast]\n" +
				"  model = \"cheap\"\n" +
				"  timeout = 30\n",
			target: "openai_base_url",
			want:   "http://127.0.0.1:3425/backend-api/codex",
		},
		{
			name:   "yaml 有注释/空行/缩进块",
			format: formatYAML,
			old: "# 顶部注释\n" +
				"openai-api-base: http://old/v1\n" +
				"openai-api-key: old-key\n" +
				"\n" +
				"read:\n" +
				"  - README.md\n" +
				"  - docs/*.md\n",
			target: "openai-api-base",
			want:   "http://127.0.0.1:3425/v1",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, changed, err := mergeFlatText([]byte(c.old), map[string]string{c.target: c.want}, c.format)
			if err != nil {
				t.Fatalf("不该失败：%v", err)
			}
			if !changed {
				t.Fatal("应当报告改动")
			}
			oldLines := strings.Split(strings.TrimSuffix(c.old, "\n"), "\n")
			newLines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			// 结论要证的是「没有行被删、被改，只有新增 + 目标行被替换」：
			// 把原文里除目标行以外的每一行按顺序在结果里找一个一字不差的原位。
			var originals []string
			for _, line := range oldLines {
				if strings.HasPrefix(line, c.target) {
					continue // 这一行允许被替换
				}
				originals = append(originals, line)
			}
			i := 0
			for _, want := range originals {
				found := false
				for i < len(newLines) {
					if newLines[i] == want {
						found = true
						i++
						break
					}
					i++
				}
				if !found {
					t.Fatalf("这行不见了或被改了：%q\n完整结果：\n%s", want, out)
				}
			}
			// 目标键只出现一次（既没写出两行，也没把原来的留下）
			n := 0
			for _, line := range newLines {
				if strings.HasPrefix(line, c.target) {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("目标键应当恰好出现一次，实际 %d 次：\n%s", n, out)
			}
			// 注释与缩进的具体断言（把「逐字保留」这句话钉住）
			for _, must := range []string{"# 顶部注释", "  - README.md", "  timeout = 30", "  model = \"cheap\"", "  1,"} {
				if strings.Contains(c.old, must) && !strings.Contains(string(out), must) {
					t.Fatalf("这行必须原样保留：%q\n%s", must, out)
				}
			}
		})
	}
}

// TestMergeFlatTextIsIdempotentAfterAppend：第二次跑必须一个字节都不变（不重复追加、不重排）。
func TestMergeFlatTextIsIdempotentAfterAppend(t *testing.T) {
	old := "# 注释\nmodel = \"gpt-5\"\n\n[profiles.fast]\nmodel = \"cheap\"\n"
	set := map[string]string{"model_provider": "magpie", "openai_base_url": "http://127.0.0.1:3425/x"}
	out, changed, err := mergeFlatText([]byte(old), set, formatTOML)
	if err != nil || !changed {
		t.Fatalf("第一次应当写入：%v %v", err, changed)
	}
	out2, changed2, err := mergeFlatText(out, set, formatTOML)
	if err != nil {
		t.Fatal(err)
	}
	if changed2 || !bytes.Equal(out, out2) {
		t.Fatalf("第二次必须幂等：\n第一次：\n%s\n第二次：\n%s", out, out2)
	}
}

// TestMergeTOMLAppendPlacement 固定「新键落在表头之前、且结尾只有一个换行」这两件事。
func TestMergeTOMLAppendPlacement(t *testing.T) {
	old := "model = \"gpt-5\"\n\n[profiles.fast]\nmodel = \"cheap\"\n"
	out, _, err := mergeFlatText([]byte(old), map[string]string{"model_provider": "magpie"}, formatTOML)
	if err != nil {
		t.Fatal(err)
	}
	want := "model = \"gpt-5\"\n\nmodel_provider = \"magpie\"\n\n[profiles.fast]\nmodel = \"cheap\"\n"
	if string(out) != want {
		t.Fatalf("插入位置/空行不对：\n实际：%q\n期望：%q", out, want)
	}
	// 没有表头时：接在最后一条内容后面，结尾保持一个换行
	out2, _, err := mergeFlatText([]byte("model = \"gpt-5\"\n"), map[string]string{"model_provider": "magpie"}, formatTOML)
	if err != nil {
		t.Fatal(err)
	}
	want2 := "model = \"gpt-5\"\n\nmodel_provider = \"magpie\"\n"
	if string(out2) != want2 {
		t.Fatalf("没有表头时插入不对：\n实际：%q\n期望：%q", out2, want2)
	}
}

// TestMergeFlatTextRejectsDottedKey：点号路径在文本级合并里没有正确语义，必须停手而不是写个字面键名。
func TestMergeFlatTextRejectsDottedKey(t *testing.T) {
	for _, format := range []textFormat{formatTOML, formatYAML} {
		_, _, err := mergeFlatText([]byte("a = 1\n"), map[string]string{"env.A": "1"}, format)
		if err == nil {
			t.Fatalf("点号路径必须停手（format=%v）", format)
		}
		if !strings.Contains(err.Error(), "点号路径") {
			t.Fatalf("错误要说清原因：%v", err)
		}
	}
}
