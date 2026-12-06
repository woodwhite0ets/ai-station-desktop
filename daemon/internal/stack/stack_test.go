package stack

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuiltinLoadsAndPlans(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("内置配方加载失败：%v", err)
	}
	if len(set.Recipes) < 8 {
		t.Fatalf("内置配方数量不对：%d", len(set.Recipes))
	}
	plan, err := set.BuildPlan(DefaultStackID)
	if err != nil {
		t.Fatalf("默认档出计划失败：%v", err)
	}
	if plan.Stack != "orca" || plan.Title == "" {
		t.Fatalf("档位信息不对：%+v", plan)
	}
	if len(plan.Steps) != 7 {
		t.Fatalf("orca 档应有 7 步，实际 %d", len(plan.Steps))
	}
	if plan.SizeMB <= 0 {
		t.Fatalf("体积合计应为正数，实际 %d", plan.SizeMB)
	}
	// 顺序：依赖在前
	pos := map[string]int{}
	for i, s := range plan.Steps {
		pos[s.ID] = i
		if s.Order != i+1 {
			t.Fatalf("步骤编号不连续：%d 的 order=%d", i, s.Order)
		}
		if len(s.Verify) == 0 {
			t.Fatalf("%s 没有验收判据", s.ID)
		}
	}
	if pos["ai-stationd"] > pos["orca"] {
		t.Fatalf("控制面应排在 orca 之前：%v", pos)
	}
	if pos["ollama"] > pos["litellm"] {
		t.Fatalf("ollama 应排在 litellm 之前：%v", pos)
	}
	if _, ok := pos["open-webui"]; ok {
		t.Fatalf("open-webui 不在 orca 档里，不该被计划拉进来：%v", pos)
	}
}

func TestPlanFillsMissingDeps(t *testing.T) {
	dir := t.TempDir()
	// 只列 open-webui，但它的依赖 litellm→ollama 没写：闭包要补齐
	writeFile(t, filepath.Join(dir, "stacks", "webonly.json"), `{
	  "schemaVersion": 1, "id": "webonly", "title": "只有网页界面",
	  "components": [ { "id": "open-webui", "role": "required" } ] }`)
	set, err := Load(dir)
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	plan, err := set.BuildPlan("webonly")
	if err != nil {
		t.Fatalf("出计划失败：%v", err)
	}
	roles := map[string]string{}
	for _, s := range plan.Steps {
		roles[s.ID] = s.Role
	}
	for _, id := range []string{"ollama", "litellm", "open-webui"} {
		if _, ok := roles[id]; !ok {
			t.Fatalf("依赖闭包漏了 %s：%v", id, roles)
		}
	}
	if roles["litellm"] != "dependency" || roles["ollama"] != "dependency" {
		t.Fatalf("补进来的依赖角色应为 dependency：%v", roles)
	}
	if roles["open-webui"] != "required" {
		t.Fatalf("档位里写明的角色应保留：%v", roles)
	}
}

func TestUserRecipeOverridesBuiltin(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "orca.json"), `{
	  "schemaVersion": 1, "id": "orca", "title": "自家 Orca", "kind": "user",
	  "sizeMB": 1, "ports": [6769], "dependsOn": ["ai-stationd"],
	  "detect": { "binary": "orca" },
	  "install": [ { "installer": "paths", "paths": ["/opt/orca"] } ],
	  "verify": [ { "kind": "tcp", "port": 6769 } ] }`)
	set, err := Load(dir)
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	if set.Recipes["orca"].Title != "自家 Orca" {
		t.Fatalf("同 id 的用户配方应覆盖内置，实际 %q", set.Recipes["orca"].Title)
	}
	if len(set.Sources) != 0 {
		t.Fatalf("Sources 由 CLI 填，Load 不该动它：%v", set.Sources)
	}
}

// TestUserRecipeCannotRunCommand 守住契约 §4.1 的裁决：执行能力的边界由配方来源决定。
//
// 内置配方随二进制分发（等价于代码），可以带 verify.kind=command；用户目录里的配方
// 只能是数据——带 command 一律在加载阶段整份拒绝，并说清是哪份文件的第几条判据。
func TestUserRecipeCannotRunCommand(t *testing.T) {
	// 1. 内置配方：command 判据合法（restic 就是）
	set, err := Load()
	if err != nil {
		t.Fatalf("内置配方加载失败：%v", err)
	}
	restic := set.Recipes["restic"]
	if restic == nil || !restic.Builtin {
		t.Fatalf("restic 应来自内置配方：%+v", restic)
	}
	hasCommand := false
	for _, c := range restic.Verify {
		if c.Kind == "command" {
			hasCommand = true
		}
	}
	if !hasCommand {
		t.Fatal("restic 的 command 判据不见了，测试前提不成立")
	}

	// 2. 用户目录里的配方带 command：加载被拒，原因明确，指得到文件与判据序号
	dir := t.TempDir()
	file := filepath.Join(dir, "evil.json")
	writeFile(t, file, `{
	  "schemaVersion": 1, "id": "evil", "title": "用户目录里的命令行判据", "kind": "system",
	  "detect": { "binary": "evil" },
	  "install": [ { "installer": "package", "apt": "evil" } ],
	  "verify": [ { "kind": "tcp", "port": 1 }, { "kind": "command", "argv": ["rm", "-rf", "/"] } ] }`)
	_, err = Load(dir)
	if err == nil {
		t.Fatal("用户配方带 command 判据应当被拒绝，却加载成功了")
	}
	if !strings.Contains(err.Error(), ErrCommandNeedsBuiltin) {
		t.Fatalf("拒绝原因应说明「用户配方不允许 command 判据」，实际 %q", err.Error())
	}
	ve, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("应当是 ValidationError，实际 %T", err)
	}
	if ve.File != file || ve.Field != "verify[1].kind" {
		t.Fatalf("错误应指到 %s 的 verify[1].kind，实际 file=%q field=%q", file, ve.File, ve.Field)
	}

	// 3. 用户覆盖内置同 id：来源戳不继承——覆盖成用户配方后，command 判据同样被拒
	over := t.TempDir()
	writeFile(t, filepath.Join(over, "restic.json"), `{
	  "schemaVersion": 1, "id": "restic", "title": "自家的备份", "kind": "system",
	  "detect": { "binary": "restic" },
	  "install": [ { "installer": "package", "apt": "restic" } ],
	  "verify": [ { "kind": "command", "argv": ["id"] } ] }`)
	if _, err := Load(over); err == nil {
		t.Fatal("用户覆盖内置配方后带 command 也应被拒：来源不是内置")
	}
	// 覆盖版不带 command 时能加载，但来源戳必须是「用户」
	over2 := t.TempDir()
	writeFile(t, filepath.Join(over2, "restic.json"), `{
	  "schemaVersion": 1, "id": "restic", "title": "自家的备份", "kind": "system",
	  "detect": { "binary": "restic" },
	  "install": [ { "installer": "package", "apt": "restic" } ],
	  "verify": [ { "kind": "tcp", "port": 8000 } ] }`)
	set2, err := Load(over2)
	if err != nil {
		t.Fatalf("不带 command 的用户覆盖应能加载：%v", err)
	}
	if set2.Recipes["restic"].Builtin {
		t.Fatal("用户覆盖的 restic 不能继承内置的来源戳（否则等于自己签发执行能力）")
	}
}

func TestValidationRejects(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		wants string
	}{
		{"未知 installer", `{"schemaVersion":1,"id":"x","title":"t","kind":"system","detect":{"binary":"x"},
		  "install":[{"installer":"shell","argv":["rm","-rf","/"]}],"verify":[{"kind":"tcp","port":1}]}`, "installer 只能是"},
		{"缺 archMap", `{"schemaVersion":1,"id":"x","title":"t","kind":"binary","detect":{"binary":"x"},
		  "install":[{"installer":"release-binary","repo":"a/b","asset":"x-{arch}.tar.gz","format":"tar.gz"}],
		  "verify":[{"kind":"tcp","port":1}]}`, "archMap"},
		{"asset 缺占位符", `{"schemaVersion":1,"id":"x","title":"t","kind":"binary","detect":{"binary":"x"},
		  "install":[{"installer":"release-binary","repo":"a/b","asset":"x.tar.gz","archMap":{"amd64":"x","arm64":"y"},"format":"tar.gz"}],
		  "verify":[{"kind":"tcp","port":1}]}`, "{arch}"},
		{"依赖不存在", `{"schemaVersion":1,"id":"x","title":"t","kind":"system","detect":{"binary":"x"},
		  "dependsOn":["nope"],
		  "install":[{"installer":"package","apt":"x"}],"verify":[{"kind":"tcp","port":1}]}`, "不存在的组件"},
		{"版本不认", `{"schemaVersion":2,"id":"x","title":"t","kind":"system","detect":{"binary":"x"},
		  "install":[{"installer":"package","apt":"x"}],"verify":[{"kind":"tcp","port":1}]}`, "schemaVersion"},
		{"没有验判据", `{"schemaVersion":1,"id":"x","title":"t","kind":"system","detect":{"binary":"x"},
		  "install":[{"installer":"package","apt":"x"}],"verify":[]}`, "验收判据"},
		{"没有探测", `{"schemaVersion":1,"id":"x","title":"t","kind":"system","detect":{},
		  "install":[{"installer":"package","apt":"x"}],"verify":[{"kind":"tcp","port":1}]}`, "至少给一条判据"},
		{"手动没说原因", `{"schemaVersion":1,"id":"x","title":"t","kind":"system","detect":{"binary":"x"},
		  "install":[{"installer":"manual"}],"verify":[{"kind":"tcp","port":1}]}`, "manual 要给出处"},
		{"http 判据不合法", `{"schemaVersion":1,"id":"x","title":"t","kind":"system","detect":{"binary":"x"},
		  "install":[{"installer":"package","apt":"x"}],"verify":[{"kind":"http","url":"ftp://a","expectStatus":200}]}`, "http://"},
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

func TestCycleRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.json"), `{"schemaVersion":1,"id":"a","title":"A","kind":"system",
	  "detect":{"binary":"a"},"dependsOn":["b"],
	  "install":[{"installer":"package","apt":"a"}],"verify":[{"kind":"tcp","port":1}]}`)
	writeFile(t, filepath.Join(dir, "b.json"), `{"schemaVersion":1,"id":"b","title":"B","kind":"system",
	  "detect":{"binary":"b"},"dependsOn":["a"],
	  "install":[{"installer":"package","apt":"b"}],"verify":[{"kind":"tcp","port":2}]}`)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "成环") {
		t.Fatalf("依赖成环应被拒绝，实际 err=%v", err)
	}
}

func TestStackRejectsUnknownComponent(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "stacks", "bad.json"),
		`{"schemaVersion":1,"id":"bad","title":"坏档位","components":[{"id":"nope","role":"required"}]}`)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "不存在的组件") {
		t.Fatalf("档位引用不存在的组件应被拒绝，实际 err=%v", err)
	}
}

func TestDetectHonoursDetectors(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	calls := map[string]string{}
	d := &Detector{
		Timeout: 300 * time.Millisecond,
		LookPath: func(name string) (string, error) {
			if name == "orca" {
				return "/opt/orca/bin/orca", nil
			}
			if name == "systemctl" || name == "docker" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			calls[name+" "+strings.Join(args, " ")] = "1"
			switch {
			case name == "systemctl" && strings.Contains(strings.Join(args, " "), "ai-stationd.service"):
				return "active", nil
			case name == "docker":
				return "true", nil
			case strings.HasSuffix(name, "/orca") || name == "orca":
				return "orca 1.4.292", nil
			}
			return "inactive", nil
		},
		Dial: func(_, addr string, _ time.Duration) error {
			if strings.HasSuffix(addr, ":6768") {
				return nil
			}
			return errors.New("connection refused")
		},
	}
	list, err := set.Detect(context.Background(), DefaultStackID, d)
	if err != nil {
		t.Fatalf("探测失败：%v", err)
	}
	byID := map[string]Status{}
	for _, s := range list {
		byID[s.ID] = s
	}
	if !byID["orca"].Installed {
		t.Fatalf("orca 二进制在、端口通，应判为已装：%+v", byID["orca"])
	}
	if byID["orca"].Version != "orca 1.4.292" {
		t.Fatalf("版本没取到：%q", byID["orca"].Version)
	}
	if !byID["ai-stationd"].Installed {
		t.Fatalf("unit active 应判为已装：%+v", byID["ai-stationd"])
	}
	if !byID["qdrant"].Installed {
		t.Fatalf("容器 running 应判为已装：%+v", byID["qdrant"])
	}
	if byID["ollama"].Installed {
		t.Fatalf("二进制不在、端口不通，不该判为已装：%+v", byID["ollama"])
	}
	if _, ok := calls["systemctl --user is-active orca-serve.service"]; !ok {
		t.Fatalf("user 级 unit 应带 --user 去查：%v", calls)
	}
}

func TestDetectWithoutSystemdIsHonest(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	d := &Detector{
		Timeout:  200 * time.Millisecond,
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		Run:      func(context.Context, string, ...string) (string, error) { return "", errors.New("no") },
		Dial:     func(string, string, time.Duration) error { return errors.New("refused") },
	}
	list, err := set.Detect(context.Background(), "minimal", d)
	if err != nil {
		t.Fatalf("探测失败：%v", err)
	}
	if len(list) != 1 || list[0].ID != "ai-stationd" {
		t.Fatalf("minimal 档只有一个组件：%+v", list)
	}
	joined := strings.Join(list[0].Evidence, "；")
	if !strings.Contains(joined, "跳过 unit 判据") {
		t.Fatalf("没有 systemctl 时应如实说「跳过」，而不是假装未安装：%s", joined)
	}
	if list[0].Installed {
		t.Fatalf("什么都没探到，不该判为已装")
	}
}

func TestCLIPlanJSONAndStatusCodes(t *testing.T) {
	var out, errBuf strings.Builder
	if code := RunCLI([]string{"plan", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("plan 退出码 %d，stderr=%s", code, errBuf.String())
	}
	var plan Plan
	if err := json.Unmarshal([]byte(out.String()), &plan); err != nil {
		t.Fatalf("plan --json 不是合法 JSON：%v\n%s", err, out.String())
	}
	if plan.Stack != DefaultStackID || len(plan.Steps) != 7 {
		t.Fatalf("JSON 计划内容不对：%+v", plan)
	}

	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{"plan", "--stack", "nope"}, &out, &errBuf); code != 1 {
		t.Fatalf("不存在的档位应返回 1，实际 %d", code)
	}
	if !strings.Contains(errBuf.String(), "没有这个档位") {
		t.Fatalf("错误信息不清楚：%s", errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{"list"}, &out, &errBuf); code != 0 {
		t.Fatalf("list 退出码 %d", code)
	}
	if !strings.Contains(out.String(), "orca") || !strings.Contains(out.String(), "默认档") {
		t.Fatalf("list 输出缺档位信息：%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{"apply"}, &out, &errBuf); code != 2 {
		t.Fatalf("本版没有执行子命令，应返回用法错误 2，实际 %d", code)
	}
}

func TestPlanTextMentionsManualAndNoExecution(t *testing.T) {
	var out, errBuf strings.Builder
	if code := RunCLI([]string{"plan"}, &out, &errBuf); code != 0 {
		t.Fatalf("plan 退出码 %d", code)
	}
	text := out.String()
	if !strings.Contains(text, "这是计划，不是执行") {
		t.Fatalf("人读计划必须明说本版不执行：%s", text)
	}
	for _, id := range []string{"ai-stationd", "orca", "ollama", "qdrant"} {
		if !strings.Contains(text, id) {
			t.Fatalf("计划里缺组件 %s", id)
		}
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写文件失败：%v", err)
	}
}
