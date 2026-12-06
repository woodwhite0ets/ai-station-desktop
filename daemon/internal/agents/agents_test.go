package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写文件失败：%v", err)
	}
}

// TestBuiltinAgentsLoad 守住「六份 agent 都在、都是内置、形状都齐」。
func TestBuiltinAgentsLoad(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("内置 agent 配置加载失败：%v", err)
	}
	want := []string{"aider", "claude", "codex", "gemini", "opencode", "qwen"}
	if got := set.IDs(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("内置 agent 应是 %v，实际 %v", want, got)
	}
	seenFormat := map[string]bool{}
	for _, a := range set.Agents {
		if !a.Builtin {
			t.Fatalf("%s 应来自内置", a.ID)
		}
		if !isPathLike(a.Configure.Path) {
			t.Fatalf("%s 的 configure.path 不是绝对路径也不是 ~/ 开头：%q", a.ID, a.Configure.Path)
		}
		seenFormat[a.Configure.Format] = true
		if len(a.Verify) == 0 {
			t.Fatalf("%s 没有验收判据", a.ID)
		}
	}
	// 四种合并方式都要有真实用例，否则 M6 的四种实现等于没定形
	for _, f := range []string{FormatJSONMerge, FormatTOMLMerge, FormatYAMLMerge, FormatEnvAppend} {
		if !seenFormat[f] {
			t.Fatalf("内置 agent 里没有 %s 的用例（M6 的四种合并实现就没有参照）", f)
		}
	}
}

// TestPlanStepsRedactKey 守住最容易翻车的一条：key 绝不出现在 plan 里。
func TestPlanStepsRedactKey(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	steps := set.PlanSteps()
	if len(steps) != len(set.Agents) {
		t.Fatalf("plan 条数=%d，期望 %d", len(steps), len(set.Agents))
	}
	hasSecret := false
	for _, s := range steps {
		if s.Order <= 0 || s.ID == "" || s.Title == "" || s.Path == "" || s.Format == "" || len(s.Keys) == 0 {
			t.Fatalf("配置块字段不全：%+v", s)
		}
		for _, kv := range s.Keys {
			if strings.Contains(kv.Value, PlaceholderKey) {
				t.Fatalf("%s 的 %s 没打码：%q", s.ID, kv.Key, kv.Value)
			}
			if strings.Contains(kv.Value, RedactedValue) {
				hasSecret = true
			}
		}
	}
	if !hasSecret {
		t.Fatal("内置配置里明明有 key 占位符，plan 里应当看到打码后的 ***")
	}
	// 地址不打码：用户要知道自己被接到哪
	claude := steps[1] // aider, claude, …（按 id 排序）
	if claude.ID != "claude" {
		t.Fatalf("顺序应按 id 稳定排列，第二份应是 claude，实际 %q", claude.ID)
	}
	if !strings.Contains(claude.Keys[1].Value, PlaceholderBaseURL) {
		t.Fatalf("baseUrl 占位符应原样保留（不打码）：%+v", claude.Keys)
	}
}

func TestRejectsBadAgent(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		wants string
	}{
		{"schemaVersion 不认", `{"schemaVersion":2,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{"a":"b"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "schemaVersion"},
		{"format 枚举", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"ini-merge","path":"/tmp/x.json","set":{"a":"b"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "json-merge / toml-merge / yaml-merge / env-append"},
		{"path 必须绝对或 ~", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"settings.json","set":{"a":"b"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "绝对路径"},
		{"path 不许 ..", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"~/.config/../../etc/x","set":{"a":"b"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, ".."},
		{"env-append 键必须单段", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"env-append","path":"~/.x.env","set":{"env.A":"b"}},
		  "verify":[{"kind":"presence"}]}`, "单段"},
		{"键要合法点号路径", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{"env..A":"b"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "点号路径"},
		{"只允许两种占位符", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{"env.A":"{{gateway.token}}"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "只允许"},
		{"占位符没写完整", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{"env.A":"{{gateway.baseUrl"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "没写完整"},
		{"没有要设的键", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "至少要有一个要设的键"},
		{"没有探测判据", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{"a":"b"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "至少给一条判据"},
		{"路径候选要绝对", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binaries":["bin/x"]},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{"a":"b"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "绝对路径"},
		{"没有验收", `{"schemaVersion":1,"id":"x","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{"a":"b"}},
		  "verify":[]}`, "至少要有一条验收判据"},
		{"id 字符集", `{"schemaVersion":1,"id":"X y","title":"X",
		  "detect":{"binary":"x"},"configure":{"format":"json-merge","path":"/tmp/x.json","set":{"a":"b"}},
		  "verify":[{"kind":"command","argv":["x"]}]}`, "只允许小写字母"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "x.json"), c.body)
		_, err := Load(dir)
		if err == nil {
			t.Fatalf("%s：应当拒绝，却通过了", c.name)
		}
		if !strings.Contains(err.Error(), c.wants) {
			t.Fatalf("%s：错误应含 %q，实际 %q", c.name, c.wants, err.Error())
		}
	}
}

// TestUserAgentIsDataNotCode 与 recipes §4.1 同一条规矩：
// 用户目录里的 agent 配方只能是数据，带 command 判据一律拒绝；
// 只用 presence 判据的用户配方可以加载（叠加在内置那六份之上）。
func TestUserAgentIsDataNotCode(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "evil.json"), `{
	  "schemaVersion": 1, "id": "evil", "title": "想跑命令的配置",
	  "detect": { "binary": "evil" },
	  "configure": { "format": "json-merge", "path": "~/.evil.json", "set": { "env.A": "{{gateway.baseUrl}}" } },
	  "verify": [ { "kind": "command", "argv": ["rm", "-rf", "/"] } ] }`)
	_, err := Load(dir)
	if err == nil {
		t.Fatal("用户 agent 配方带 command 判据应被拒绝")
	}
	if !strings.Contains(err.Error(), ErrCommandNeedsBuiltin) {
		t.Fatalf("拒绝原因应说明来源规则，实际 %q", err.Error())
	}

	dir2 := t.TempDir()
	writeFile(t, filepath.Join(dir2, "mine.json"), `{
	  "schemaVersion": 1, "id": "mine", "title": "自家 agent",
	  "detect": { "binary": "mine" },
	  "configure": { "format": "env-append", "path": "~/.mine.env", "set": { "MY_KEY": "{{gateway.key}}" } },
	  "verify": [ { "kind": "presence" } ] }`)
	set, err := Load(dir2)
	if err != nil {
		t.Fatalf("只用 presence 的用户配方应能加载：%v", err)
	}
	if len(set.Agents) != 7 {
		t.Fatalf("用户配方应叠加在内置六份之上，实际 %d 份", len(set.Agents))
	}
}

// TestDuplicateIDRejected 守住 id 唯一：两份配置写同一个文件，M6 不知道该听谁的。
func TestDuplicateIDRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "claude.json"), `{
	  "schemaVersion": 1, "id": "claude", "title": "重复的 claude",
	  "detect": { "binary": "claude" },
	  "configure": { "format": "json-merge", "path": "~/.claude/settings.json", "set": { "env.A": "x" } },
	  "verify": [ { "kind": "command", "argv": ["claude", "--version"] } ] }`)
	_, err := Load(dir)
	if err == nil {
		t.Fatal("id 重复应被拒绝")
	}
	if !strings.Contains(err.Error(), "id 重复") {
		t.Fatalf("错误应点明 id 重复，实际 %q", err.Error())
	}
}

// TestValueLiteralAroundPlaceholder 守住「占位符后面可以接字面量」：
// codex 的 base_url 要带 /backend-api/codex 子路径，这个必须合法。
func TestValueLiteralAroundPlaceholder(t *testing.T) {
	if err := checkValue(PlaceholderBaseURL + "/backend-api/codex"); err != nil {
		t.Fatalf("占位符 + 字面量应当合法：%v", err)
	}
	if err := checkValue("plain-value"); err != nil {
		t.Fatalf("纯字面量应当合法：%v", err)
	}
	if err := checkValue("{{gateway.key}}"); err != nil {
		t.Fatalf("key 占位符应当合法：%v", err)
	}
	if got := Redacted("Bearer {{gateway.key}}"); got != "Bearer "+RedactedValue {
		t.Fatalf("Redacted 结果不对：%q", got)
	}
	if !IsSecret("{{gateway.key}}") || IsSecret(PlaceholderBaseURL) {
		t.Fatal("IsSecret 只应对含 key 的值成立")
	}
}
