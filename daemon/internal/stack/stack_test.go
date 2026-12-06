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

	"ai-station-desktop/daemon/internal/agents"
)

func TestBuiltinLoadsAndPlans(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("内置配方加载失败：%v", err)
	}
	// 内置配方只剩默认链路 + 两个可选知识库 + 控制面自己：谁让你加的其他的。
	want := []string{"ai-stationd", "kb", "kb-memos", "kb-silverbullet", "magpie", "orca"}
	if got := set.RecipeIDs(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("内置配方应是 %v，实际 %v", want, got)
	}
	plan, err := set.BuildPlan(DefaultStackID)
	if err != nil {
		t.Fatalf("默认档出计划失败：%v", err)
	}
	if plan.Stack != "orca" || plan.Title == "" {
		t.Fatalf("档位信息不对：%+v", plan)
	}
	// 默认档只有三件：orca → magpie → kb（ai-stationd 是执行者本身，不是装配对象）
	if len(plan.Steps) != 3 {
		t.Fatalf("orca 档应有 3 步，实际 %d", len(plan.Steps))
	}
	pos := map[string]int{}
	for i, s := range plan.Steps {
		pos[s.ID] = i
		if s.Order != i+1 {
			t.Fatalf("步骤编号不连续：%d 的 order=%d", i, s.Order)
		}
		if len(s.Verify) == 0 {
			t.Fatalf("%s 没有验收判据", s.ID)
		}
		if _, ok := pos["ai-stationd"]; ok {
			t.Fatalf("ai-stationd 不在 orca 档里，不该被计划拉进来：%v", pos)
		}
	}
	if !(pos["orca"] < pos["magpie"] && pos["magpie"] < pos["kb"]) {
		t.Fatalf("顺序应是 orca → magpie → kb：%v", pos)
	}

	// 装完要真在跑：orca / magpie 必须带 service 块，形态写清而不是留给用户猜。
	for _, id := range []string{"orca", "magpie"} {
		svc := set.Recipes[id].Service
		if svc == nil {
			t.Fatalf("%s 缺 service 块（装完必须能常驻）", id)
		}
		if svc.Manager != ServiceSystemdUser {
			t.Fatalf("%s 的 service.manager 应是 systemd-user，实际 %q", id, svc.Manager)
		}
		if !isAbsOrHomePath(svc.Exec) {
			t.Fatalf("%s 的 service.exec 必须是绝对路径或 ~/ 开头，实际 %q", id, svc.Exec)
		}
		if svc.Env["PATH"] != ServicePathPlaceholder {
			t.Fatalf("%s 的 service.env.PATH 必须显式写占位值，实际 %q", id, svc.Env["PATH"])
		}
	}
	// 知识库默认零服务：不该有 service 块。
	if set.Recipes["kb"].Service != nil {
		t.Fatal("kb 默认档必须零常驻服务，不该写 service")
	}
	if set.Recipes["kb"].Install[0].Installer != InstallerPaths {
		t.Fatalf("kb 的装配动作就是建目录（paths），实际 %q", set.Recipes["kb"].Install[0].Installer)
	}
}

func TestPlanFillsMissingDeps(t *testing.T) {
	dir := t.TempDir()
	// 用户只列自己的 chat 配方，但它的依赖 magpie 没写：闭包要补齐
	writeFile(t, filepath.Join(dir, "stacks", "chatonly.json"), `{
	  "schemaVersion": 1, "id": "chatonly", "title": "只装一个前端",
	  "components": [ { "id": "chat", "role": "required" } ] }`)
	writeFile(t, filepath.Join(dir, "chat.json"), `{
	  "schemaVersion": 1, "id": "chat", "title": "聊天前端", "kind": "docker",
	  "dependsOn": ["magpie"],
	  "detect": { "container": "chat" },
	  "install": [ { "installer": "docker-image", "image": "ghcr.io/x/chat", "container": "chat" } ],
	  "verify": [ { "kind": "tcp", "port": 3100 } ] }`)
	set, err := Load(dir)
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	plan, err := set.BuildPlan("chatonly")
	if err != nil {
		t.Fatalf("出计划失败：%v", err)
	}
	roles := map[string]string{}
	for _, s := range plan.Steps {
		roles[s.ID] = s.Role
	}
	if roles["magpie"] != "dependency" {
		t.Fatalf("补进来的依赖角色应为 dependency：%v", roles)
	}
	if roles["chat"] != "required" {
		t.Fatalf("档位里写明的角色应保留：%v", roles)
	}
	if len(plan.Steps) != 2 || plan.Steps[0].ID != "magpie" {
		t.Fatalf("依赖应排在依赖者之前：%+v", plan.Steps)
	}
}

func TestUserRecipeOverridesBuiltin(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "orca.json"), `{
	  "schemaVersion": 1, "id": "orca", "title": "自家 Orca", "kind": "user",
	  "sizeMB": 1, "ports": [6769],
	  "detect": { "binary": "orca" },
	  "install": [ { "installer": "paths", "paths": ["/opt/orca"] } ],
	  "service": { "manager": "systemd-user", "unit": "orca-serve", "exec": "~/bin/orca-ide",
	    "args": ["serve"], "env": { "PATH": "<启动时的 PATH>" }, "enable": true },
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
	// 1. 内置配方都带内置来源戳（否则「内置可以跑 argv」这个前提就不成立）
	set, err := Load()
	if err != nil {
		t.Fatalf("内置配方加载失败：%v", err)
	}
	for _, id := range set.RecipeIDs() {
		if !set.Recipes[id].Builtin {
			t.Fatalf("%s 应来自内置配方", id)
		}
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
	writeFile(t, filepath.Join(over, "orca.json"), `{
	  "schemaVersion": 1, "id": "orca", "title": "自家的 Orca", "kind": "user",
	  "detect": { "binary": "orca" },
	  "install": [ { "installer": "paths", "paths": ["/opt/orca"] } ],
	  "service": { "manager": "systemd-user", "unit": "orca-serve", "exec": "~/bin/orca-ide",
	    "args": ["serve"], "env": { "PATH": "<启动时的 PATH>" }, "enable": true },
	  "verify": [ { "kind": "command", "argv": ["id"] } ] }`)
	if _, err := Load(over); err == nil {
		t.Fatal("用户覆盖内置配方后带 command 也应被拒：来源不是内置")
	}
	// 覆盖版不带 command 时能加载，但来源戳必须是「用户」
	over2 := t.TempDir()
	writeFile(t, filepath.Join(over2, "orca.json"), `{
	  "schemaVersion": 1, "id": "orca", "title": "自家的 Orca", "kind": "user",
	  "detect": { "binary": "orca" },
	  "install": [ { "installer": "paths", "paths": ["/opt/orca"] } ],
	  "service": { "manager": "systemd-user", "unit": "orca-serve", "exec": "~/bin/orca-ide",
	    "args": ["serve"], "env": { "PATH": "<启动时的 PATH>" }, "enable": true },
	  "verify": [ { "kind": "tcp", "port": 8000 } ] }`)
	set2, err := Load(over2)
	if err != nil {
		t.Fatalf("不带 command 的用户覆盖应能加载：%v", err)
	}
	if set2.Recipes["orca"].Builtin {
		t.Fatal("用户覆盖的 orca 不能继承内置的来源戳（否则等于自己签发执行能力）")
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
		{"path 判据要绝对路径", `{"schemaVersion":1,"id":"x","title":"t","kind":"paths","detect":{"dir":"/tmp/kb"},
		  "install":[{"installer":"paths","paths":["/tmp/kb"]}],"verify":[{"kind":"path","path":"kb"}]}`, "绝对路径"},
		{"service.manager 枚举", `{"schemaVersion":1,"id":"x","title":"t","kind":"user","detect":{"binary":"x"},
		  "install":[{"installer":"manual","why":"x"}],
		  "service":{"manager":"launchd","unit":"x","exec":"/usr/bin/x","env":{"PATH":"/usr/bin"}},
		  "verify":[{"kind":"tcp","port":1}]}`, "systemd-user / systemd-system / none"},
		{"service.exec 不许裸命令名", `{"schemaVersion":1,"id":"x","title":"t","kind":"user","detect":{"binary":"x"},
		  "install":[{"installer":"manual","why":"x"}],
		  "service":{"manager":"systemd-user","unit":"x","exec":"x","args":["serve"],"env":{"PATH":"/usr/bin"}},
		  "verify":[{"kind":"tcp","port":1}]}`, "不许写裸命令名"},
		{"service.unit 字符集", `{"schemaVersion":1,"id":"x","title":"t","kind":"user","detect":{"binary":"x"},
		  "install":[{"installer":"manual","why":"x"}],
		  "service":{"manager":"systemd-user","unit":"a/b","exec":"/usr/bin/x","env":{"PATH":"/usr/bin"}},
		  "verify":[{"kind":"tcp","port":1}]}`, "不带路径"},
		{"service.args 不许 shell 元字符", `{"schemaVersion":1,"id":"x","title":"t","kind":"user","detect":{"binary":"x"},
		  "install":[{"installer":"manual","why":"x"}],
		  "service":{"manager":"systemd-user","unit":"x","exec":"/usr/bin/x","args":["serve && rm -rf /"],"env":{"PATH":"/usr/bin"}},
		  "verify":[{"kind":"tcp","port":1}]}`, "shell 元字符"},
		{"service 必须显式写 PATH", `{"schemaVersion":1,"id":"x","title":"t","kind":"user","detect":{"binary":"x"},
		  "install":[{"installer":"manual","why":"x"}],
		  "service":{"manager":"systemd-user","unit":"x","exec":"/usr/bin/x","args":["serve"],"env":{}},
		  "verify":[{"kind":"tcp","port":1}]}`, "必须显式写 PATH"},
		{"orca 必须有 service", `{"schemaVersion":1,"id":"orca","title":"t","kind":"user","detect":{"binary":"orca"},
		  "install":[{"installer":"manual","why":"x"}],"verify":[{"kind":"tcp","port":1}]}`, "必须写 service 块"},
		{"paths 组件卸载不许用 paths", `{"schemaVersion":1,"id":"k","title":"t","kind":"paths","detect":{"dir":"~/kb"},
		  "install":[{"installer":"paths","paths":["~/kb"]}],"verify":[{"kind":"path","path":"~/kb"}],
		  "uninstall":{"installer":"paths","paths":["~/kb"]}}`, "只能用 templates"},
		{"templates 卸载要列文件", `{"schemaVersion":1,"id":"k","title":"t","kind":"paths","detect":{"dir":"~/kb"},
		  "install":[{"installer":"paths","paths":["~/kb"]}],"verify":[{"kind":"path","path":"~/kb"}],
		  "uninstall":{"installer":"templates","paths":["~/kb"]}}`, "要列出我们放进去的文件"},
		{"模板文件必须存在", `{"schemaVersion":1,"id":"k","title":"t","kind":"paths","detect":{"dir":"~/kb"},
		  "install":[{"installer":"paths","paths":["~/kb"]}],"templates":[{"from":"kb/nope.md","to":"README.md"}],
		  "verify":[{"kind":"path","path":"~/kb"}]}`, "没有这份文件"},
		{"模板目标不许带目录", `{"schemaVersion":1,"id":"k","title":"t","kind":"paths","detect":{"dir":"~/kb"},
		  "install":[{"installer":"paths","paths":["~/kb"]}],"templates":[{"from":"kb/README.md","to":"../x.md"}],
		  "verify":[{"kind":"path","path":"~/kb"}]}`, "不能带目录"},
		{"binaries 候选要绝对路径", `{"schemaVersion":1,"id":"x","title":"t","kind":"user","detect":{"binary":"x","binaries":["bin/x"]},
		  "install":[{"installer":"manual","why":"x"}],"verify":[{"kind":"tcp","port":1}]}`, "detect.binaries[0]"},
		{"args 占位符必须闭合", `{"schemaVersion":1,"id":"x","title":"t","kind":"user","detect":{"binary":"x"},
		  "install":[{"installer":"manual","why":"x"}],
		  "service":{"manager":"systemd-user","unit":"x","exec":"/usr/bin/x","args":["serve","a@b"],"env":{"PATH":"/usr/bin"}},
		  "verify":[{"kind":"tcp","port":1}]}`, "占位符没写完整"},
	}
	// manager=none 不算错：容器自带 restart 策略，确实不需要 unit。
	noneOK := []byte(`{"schemaVersion":1,"id":"x","title":"t","kind":"docker","detect":{"container":"x"},
	  "install":[{"installer":"docker-image","image":"x/y","container":"x"}],
	  "service":{"manager":"none"},
	  "verify":[{"kind":"tcp","port":1}]}`)
	noneDir := t.TempDir()
	writeFile(t, filepath.Join(noneDir, "x.json"), string(noneOK))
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
	if _, err := Load(noneDir); err != nil {
		t.Fatalf("service.manager=none 应当合法，实际 %v", err)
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
			switch name {
			case "magpie":
				return "/home/test/.local/bin/magpie", nil
			case "systemctl":
				return "/usr/bin/systemctl", nil
			}
			return "", errors.New("not found")
		},
		// orca 的 PATH 名字故意找不到：走 detect.binaries 的绝对路径候选（Stat），
		// 这正是「官方客户端装在别处」的实际情形。
		Stat: func(path string) error {
			if path == "/home/test/.local/bin/orca-ide" {
				return nil
			}
			return errors.New("no such file")
		},
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			calls[name+" "+strings.Join(args, " ")] = "1"
			switch {
			case name == "systemctl":
				return "active", nil
			case strings.HasSuffix(name, "orca-ide"):
				return "orca 1.4.292", nil
			}
			return "inactive", nil
		},
		Dial: func(_, addr string, _ time.Duration) error {
			if strings.HasSuffix(addr, ":6768") || strings.HasSuffix(addr, ":3430") {
				return nil
			}
			return errors.New("connection refused")
		},
		Home: "/home/test",
		ListDir: func(path string) ([]string, error) {
			calls["listdir "+path] = "1"
			if path != "/home/test/ai-workstation/kb" {
				return nil, errors.New("no such directory")
			}
			return []string{"README.md", "topics"}, nil // topics 是目录，不算 .md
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
		t.Fatalf("orca 的 binaries 候选路径在，应判为已装：%+v", byID["orca"])
	}
	if !strings.Contains(strings.Join(byID["orca"].Evidence, " · "), "/home/test/.local/bin/orca-ide") {
		t.Fatalf("证据里要给出解析后的绝对路径：%v", byID["orca"].Evidence)
	}
	if byID["orca"].Version != "orca 1.4.292" {
		t.Fatalf("版本没取到：%q", byID["orca"].Version)
	}
	if !byID["magpie"].Installed {
		t.Fatalf("magpie 二进制在，应判为已装：%+v", byID["magpie"])
	}
	// 知识库判据是「目录里有 .md」：目录展开 ~ 之后才去看，且隐藏项与子目录不算内容
	if !byID["kb"].Installed {
		t.Fatalf("目录里有 1 个 .md，应判为已装：%+v", byID["kb"])
	}
	if _, ok := calls["listdir /home/test/ai-workstation/kb"]; !ok {
		t.Fatalf("~/ 应展开成 home 再去读目录：%v", calls)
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
	if plan.Stack != DefaultStackID || len(plan.Steps) != 3 {
		t.Fatalf("JSON 计划内容不对：%+v", plan)
	}
	// agent 接线以「配置」形态出现在尾部独立区块，不进 steps
	if len(plan.Agents) != 6 {
		t.Fatalf("plan.agents 应有 6 份配置，实际 %d：%+v", len(plan.Agents), plan.Agents)
	}
	for _, a := range plan.Agents {
		if a.Path == "" || a.Format == "" || len(a.Keys) == 0 {
			t.Fatalf("agent 配置形状不全：%+v", a)
		}
		for _, kv := range a.Keys {
			if strings.Contains(kv.Value, "{{gateway.key}}") {
				t.Fatalf("plan 里绝不允许出现未打码的 key 占位符：%+v", kv)
			}
		}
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
	for _, id := range []string{"orca", "magpie", "kb"} {
		if !strings.Contains(text, id) {
			t.Fatalf("计划里缺组件 %s", id)
		}
	}
	// 三步之外还必须有「配置」区块：agent 不是安装步，但必须出现在计划里
	if !strings.Contains(text, "配置（把本机已装的 agent 接到网关") {
		t.Fatalf("计划尾部缺 agent 配置区块：%s", text)
	}
	if !strings.Contains(text, "claude") || !strings.Contains(text, "env.ANTHROPIC_AUTH_TOKEN = ***") {
		t.Fatalf("agent 配置区块应列出键，且 key 一律打码：%s", text)
	}
	if strings.Contains(text, "{{gateway.key}}") {
		t.Fatalf("终端输出里不允许出现未打码的 key 占位符：%s", text)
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

// TestTemplatesAreEmbedded 守住「模板必须打进二进制」：打包后的 M6 在目标机器上
// 没有源码树，模板只能从 embed 里取。顺带钉住内置配方引用的模板真的存在。
func TestTemplatesAreEmbedded(t *testing.T) {
	body, err := ReadTemplate("kb/README.md")
	if err != nil {
		t.Fatalf("内置模板读不到（没 embed 进去？）：%v", err)
	}
	if !strings.Contains(string(body), "# 知识库索引") {
		t.Fatalf("模板内容不对：%q", string(body[:40]))
	}
	names := strings.Join(TemplateNames(), ",")
	if !strings.Contains(names, "kb/README.md") {
		t.Fatalf("模板清单里应有 kb/README.md，实际 %q", names)
	}
	set, err := Load()
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	kb := set.Recipes["kb"]
	if len(kb.Templates) != 1 || kb.Templates[0].From != "kb/README.md" || kb.Templates[0].To != "README.md" {
		t.Fatalf("kb 的 templates 形状不对：%+v", kb.Templates)
	}
}

// TestServiceEnvIsRedactedInPlan 守住最容易泄露的一条：service.env 的值不许出现在
// plan 的任何输出里（真机 magpie 的 unit 就带 MAGPIE_WEB_KEY）。
func TestServiceEnvIsRedactedInPlan(t *testing.T) {
	dir := t.TempDir()
	const secret = "sekret-value-should-never-appear"
	writeFile(t, filepath.Join(dir, "x.json"), `{
	  "schemaVersion": 1, "id": "x", "title": "带 key 的 service", "kind": "user",
	  "detect": { "binary": "x" },
	  "install": [ { "installer": "manual", "why": "x" } ],
	  "service": { "manager": "systemd-user", "unit": "x", "exec": "/usr/bin/x",
	    "args": ["serve"], "env": { "PATH": "/usr/bin", "MAGPIE_WEB_KEY": "`+secret+`" }, "enable": true },
	  "verify": [ { "kind": "tcp", "port": 1 } ] }`)
	dir2 := t.TempDir()
	writeFile(t, filepath.Join(dir2, "stacks", "s.json"),
		`{"schemaVersion":1,"id":"s","title":"档","components":[{"id":"x","role":"required"}]}`)

	var out, errBuf strings.Builder
	if code := RunCLI([]string{"plan", "--stack", "s", "--recipes", dir, "--recipes", dir2, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("plan 退出码 %d，stderr=%s", code, errBuf.String())
	}
	if strings.Contains(out.String(), secret) {
		t.Fatalf("plan --json 里出现了 service.env 的明文值：%s", out.String())
	}
	if !strings.Contains(out.String(), "MAGPIE_WEB_KEY") {
		t.Fatalf("键名应保留（用户要知道会设哪些环境变量）：%s", out.String())
	}
	if !strings.Contains(out.String(), "\"envKeys\"") {
		t.Fatalf("对外形状应是 envKeys（只有键名）：%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{"plan", "--stack", "s", "--recipes", dir, "--recipes", dir2}, &out, &errBuf); code != 0 {
		t.Fatalf("plan 退出码 %d，stderr=%s", code, errBuf.String())
	}
	if strings.Contains(out.String(), secret) {
		t.Fatalf("plan 文本里出现了 service.env 的明文值：%s", out.String())
	}
	if !strings.Contains(out.String(), "env: MAGPIE_WEB_KEY、PATH") {
		t.Fatalf("文本里应只报键名：%s", out.String())
	}
}

// TestUninstallKeepsKnowledgeBaseNotes 守住数据安全：知识库卸载只删我们放的模板，
// 目录与用户笔记一律保留，而且必须把「保留了哪儿」说出来。
func TestUninstallKeepsKnowledgeBaseNotes(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	plan, err := set.BuildUninstallPlan(DefaultStackID)
	if err != nil {
		t.Fatalf("卸载预览失败：%v", err)
	}
	// 倒序：先卸依赖者，最后动被依赖的。
	if len(plan.Items) != 3 || plan.Items[0].ID != "kb" || plan.Items[2].ID != "orca" {
		t.Fatalf("卸载顺序应反过来（kb → magpie → orca）：%+v", plan.Items)
	}
	kb := plan.Items[0]
	joined := strings.Join(kb.Actions, " · ")
	if !strings.Contains(joined, "README.md（仅当内容仍是装配时放的模板）") {
		t.Fatalf("kb 卸载只允许删模板文件，实际：%v", kb.Actions)
	}
	if strings.Contains(joined, "删除 ~/ai-workstation/kb") {
		t.Fatalf("kb 卸载不许删目录：%v", kb.Actions)
	}
	keep := strings.Join(kb.Keeps, " · ")
	if !strings.Contains(keep, "知识库目录保留了你的笔记：~/ai-workstation/kb") {
		t.Fatalf("必须明说保留了哪里的笔记，实际：%v", kb.Keeps)
	}
	orcaItem := plan.Items[2]
	if !strings.Contains(strings.Join(orcaItem.Actions, " · "), "停用并删除 unit orca-serve.service") {
		t.Fatalf("orca 卸载应停掉 unit：%v", orcaItem.Actions)
	}

	// 文本输出：给用户看的那一句必须在
	var out, errBuf strings.Builder
	if code := RunCLI([]string{"uninstall"}, &out, &errBuf); code != 0 {
		t.Fatalf("uninstall 退出码 %d，stderr=%s", code, errBuf.String())
	}
	text := out.String()
	if !strings.Contains(text, "知识库目录保留了你的笔记：~/ai-workstation/kb") {
		t.Fatalf("卸载预览没说明保留笔记：%s", text)
	}
	if !strings.Contains(text, "这是预览，不是执行") {
		t.Fatalf("卸载预览必须明说不执行：%s", text)
	}
}

// TestArgsPlaceholderAndDotDot 守住两条口径：args 只允许 @LAN_ADDRESS@ 一种占位符，
// 路径一律不许出现 `..`（service.exec / verify.path / detect.dir 同一把尺子）。
func TestArgsPlaceholderAndDotDot(t *testing.T) {
	good := t.TempDir()
	writeFile(t, filepath.Join(good, "x.json"), `{
	  "schemaVersion": 1, "id": "x", "title": "LAN 占位符", "kind": "user",
	  "detect": { "binary": "x" },
	  "install": [ { "installer": "manual", "why": "x" } ],
	  "service": { "manager": "systemd-user", "unit": "x", "exec": "/usr/bin/x",
	    "args": ["serve", "--pairing-address", "@LAN_ADDRESS@"], "env": { "PATH": "/usr/bin" }, "enable": true },
	  "verify": [ { "kind": "tcp", "port": 1 } ] }`)
	if _, err := Load(good); err != nil {
		t.Fatalf("@LAN_ADDRESS@ 应当合法：%v", err)
	}

	bad := t.TempDir()
	writeFile(t, filepath.Join(bad, "x.json"), `{
	  "schemaVersion": 1, "id": "x", "title": "别的占位符", "kind": "user",
	  "detect": { "binary": "x" },
	  "install": [ { "installer": "manual", "why": "x" } ],
	  "service": { "manager": "systemd-user", "unit": "x", "exec": "/usr/bin/x",
	    "args": ["serve", "--pairing-address", "@EVIL@@"], "env": { "PATH": "/usr/bin" }, "enable": true },
	  "verify": [ { "kind": "tcp", "port": 1 } ] }`)
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "只允许 @LAN_ADDRESS@") {
		t.Fatalf("别的 @…@ 占位符应被拒，实际 err=%v", err)
	}

	for _, c := range []struct{ name, body, want string }{
		{"service.exec 含 ..", `{"schemaVersion":1,"id":"x","title":"t","kind":"user","detect":{"binary":"x"},
		  "install":[{"installer":"manual","why":"x"}],
		  "service":{"manager":"systemd-user","unit":"x","exec":"~/../../etc/passwd","env":{"PATH":"/usr/bin"}},
		  "verify":[{"kind":"tcp","port":1}]}`, "不许写裸命令名"},
		{"verify.path 含 ..", `{"schemaVersion":1,"id":"x","title":"t","kind":"paths","detect":{"dir":"~/kb"},
		  "install":[{"installer":"paths","paths":["~/kb"]}],"verify":[{"kind":"path","path":"~/../../etc"}]}`, "绝对路径"},
		{"detect.dir 含 ..", `{"schemaVersion":1,"id":"x","title":"t","kind":"paths","detect":{"dir":"~/../etc"},
		  "install":[{"installer":"paths","paths":["~/kb"]}],"verify":[{"kind":"path","path":"~/kb"}]}`, "不许出现"},
	} {
		d := t.TempDir()
		writeFile(t, filepath.Join(d, "x.json"), c.body)
		if _, err := Load(d); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：应被拒且错误含 %q，实际 err=%v", c.name, c.want, err)
		}
	}
}

// TestPlanViewIncludesAgentsAndService 守住 HTTP 面与 CLI 同源：
// PlanView 的 service / agents 与 stack plan 是同一份数据（不另算）。
func TestPlanViewIncludesAgentsAndService(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	agSet, err := agents.Load()
	if err != nil {
		t.Fatalf("agent 配置加载失败：%v", err)
	}
	view, err := set.PlanView(DefaultStackID, agSet)
	if err != nil {
		t.Fatalf("出视图失败：%v", err)
	}
	if len(view.Agents) != len(agSet.Agents) {
		t.Fatalf("agents 区块条数不对：%d vs %d", len(view.Agents), len(agSet.Agents))
	}
	byID := map[string]PlanStepView{}
	for _, s := range view.Steps {
		byID[s.ComponentID] = s
	}
	orcaStep := byID["orca"]
	if orcaStep.Service == nil || orcaStep.Service.Unit != "orca-serve.service" {
		t.Fatalf("orca 步骤应带规范化后的 service（unit 带 .service）：%+v", orcaStep.Service)
	}
	if len(orcaStep.Service.EnvKeys) != 1 || orcaStep.Service.EnvKeys[0] != "PATH" {
		t.Fatalf("service.env 对外只给键名：%+v", orcaStep.Service)
	}
	// nil 也不许崩：HTTP 层在某些路径上没有 agent 配置
	if _, err := set.PlanView(DefaultStackID, nil); err != nil {
		t.Fatalf("ag=nil 应当可用：%v", err)
	}
}
