package stack

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// fakeDetector 是 HTTP 面测试的统一替身：默认「什么都没装」，
// 且所有探针都计数，用来验证缓存真的没有重新探测。
type fakeDetector struct {
	lookPathCalls int
	runCalls      int
	dialCalls     int
	httpCalls     int

	// 可选的命中表：给了就按它判定，否则一律「不在位 / 连不上」。
	presentBinaries map[string]string
	openPorts       map[string]bool
	httpStatus      map[string]int
	httpBody        map[string]string
	runFails        bool // true 表示这些命令在本机根本跑不起来

	lastArgv []string
}

func (f *fakeDetector) detector() *Detector {
	return &Detector{
		LookPath: func(name string) (string, error) {
			f.lookPathCalls++
			if p, ok := f.presentBinaries[name]; ok {
				return p, nil
			}
			return "", exec.ErrNotFound
		},
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			f.runCalls++
			f.lastArgv = append([]string{name}, args...)
			if f.runFails {
				// 「不在本机」：连跑都跑不起来，不是跑完非零。
				return "", exec.ErrNotFound
			}
			return "", nil
		},
		Dial: func(_, addr string, _ time.Duration) error {
			f.dialCalls++
			if f.openPorts[addr] {
				return nil
			}
			return errors.New("connection refused")
		},
		HTTP: func(_ context.Context, url string) (int, string, error) {
			f.httpCalls++
			if code, ok := f.httpStatus[url]; ok {
				return code, f.httpBody[url], nil
			}
			return 0, "", errors.New("connection refused")
		},
		Timeout: 10 * time.Millisecond,
	}
}

// TestPlanViewTopoOrderAndDependencyRole 守住 HTTP 面的顺序与角色：
// 依赖总在依赖者之前；只列用户的 chat 配方时 magpie 由依赖闭包补进来，
// 角色是 dependency，order 连续，空数组是 []（不是 null）。
func TestPlanViewTopoOrderAndDependencyRole(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/stacks/chatonly.json", `{
	  "schemaVersion": 1, "id": "chatonly", "title": "只装一个前端",
	  "components": [ { "id": "chat", "role": "required" } ] }`)
	writeFile(t, dir+"/chat.json", `{
	  "schemaVersion": 1, "id": "chat", "title": "聊天前端", "kind": "docker",
	  "dependsOn": ["magpie"],
	  "detect": { "container": "chat" },
	  "install": [ { "installer": "docker-image", "image": "ghcr.io/x/chat", "container": "chat" } ],
	  "verify": [ { "kind": "tcp", "port": 3100 } ] }`)
	set, err := Load(dir)
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	view, err := set.PlanView("chatonly", nil)
	if err != nil {
		t.Fatalf("出视图失败：%v", err)
	}
	if view.Stack.ID != "chatonly" || view.Stack.Title == "" {
		t.Fatalf("档位视图不对：%+v", view.Stack)
	}
	// stack.components 只放档位里写明的组件，依赖不混进来。
	if len(view.Stack.Components) != 1 || view.Stack.Components[0].ID != "chat" {
		t.Fatalf("stack.components 不该包含补进来的依赖：%+v", view.Stack.Components)
	}
	if view.Stack.Components[0].Title == "" || view.Stack.Components[0].Role != "required" {
		t.Fatalf("stack.components 字段不全：%+v", view.Stack.Components[0])
	}

	pos := map[string]int{}
	roles := map[string]string{}
	for i, s := range view.Steps {
		pos[s.ComponentID] = i
		roles[s.ComponentID] = s.Role
		if s.Order != i+1 {
			t.Fatalf("order 必须从 1 连续：%s 的 order=%d（下标 %d）", s.ComponentID, s.Order, i)
		}
		if s.ComponentID == "" || s.Title == "" || s.Kind == "" || s.Installer == "" {
			t.Fatalf("步骤字段不全：%+v", s)
		}
		if s.DependsOn == nil || s.Ports == nil || s.Verify == nil {
			t.Fatalf("%s 的空数组应是 []，不能是 null：%+v", s.ComponentID, s)
		}
	}
	if len(view.Steps) != 2 {
		t.Fatalf("chatonly 应有 2 步，实际 %d：%+v", len(view.Steps), view.Steps)
	}
	if pos["magpie"] > pos["chat"] {
		t.Fatalf("拓扑序不对（magpie → chat）：%v", pos)
	}
	if roles["magpie"] != "dependency" {
		t.Fatalf("补进来的依赖角色应为 dependency：%v", roles)
	}
	if roles["chat"] != "required" {
		t.Fatalf("档位里写明的角色应保留：%v", roles)
	}
	if view.Steps[pos["chat"]].DependsOn[0] != "magpie" {
		t.Fatalf("dependsOn 应原样透出：%+v", view.Steps[pos["chat"]])
	}
}

// TestPlanViewRejectsCycle 守住成环在出口就拒：不给一份排不出来的「计划」。
func TestPlanViewRejectsCycle(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.json", `{"schemaVersion":1,"id":"a","title":"A","kind":"system","detect":{"binary":"a"},
	  "dependsOn":["b"],"install":[{"installer":"manual","why":"x"}],"verify":[{"kind":"tcp","port":1}]}`)
	writeFile(t, dir+"/b.json", `{"schemaVersion":1,"id":"b","title":"B","kind":"system","detect":{"binary":"b"},
	  "dependsOn":["a"],"install":[{"installer":"manual","why":"x"}],"verify":[{"kind":"tcp","port":1}]}`)
	_, err := Load(dir)
	if err == nil {
		t.Fatal("成环必须被拒绝")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) || !strings.Contains(ve.Msg, "成环") {
		t.Fatalf("错误应是「依赖成环」的 ValidationError，实际 %v", err)
	}
}

// TestStatusReportRequiredMissing 守住退出语义：必需组件缺失就 requiredMissing>0
// （与 CLI `stack status` 的退出码 1 同一判据）。
func TestStatusReportRequiredMissing(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("内置配方加载失败：%v", err)
	}
	fake := &fakeDetector{runFails: true}
	rep, err := set.StatusReport(context.Background(), DefaultStackID, fake.detector())
	if err != nil {
		t.Fatalf("探测失败：%v", err)
	}
	if len(rep.Components) != 3 {
		t.Fatalf("orca 档应有 3 个组件，实际 %d", len(rep.Components))
	}
	if rep.Stack.ID != "orca" || rep.Stack.Title == "" {
		t.Fatalf("stack 字段不对：%+v", rep.Stack)
	}
	if rep.Summary.Present != 0 || rep.Summary.Missing != 3 {
		t.Fatalf("替身里什么都没装：%+v", rep.Summary)
	}
	if rep.Summary.RequiredMissing != 3 {
		t.Fatalf("orca 档三件都是必需，实际 requiredMissing=%d", rep.Summary.RequiredMissing)
	}
	for _, c := range rep.Components {
		if c.ID == "" || c.Title == "" || c.Kind == "" || c.Role == "" {
			t.Fatalf("组件字段不全：%+v", c)
		}
		if c.Evidence == nil || len(c.Evidence) == 0 {
			t.Fatalf("%s 必须给出证据（哪怕是否定证据）：%+v", c.ID, c)
		}
		if len(c.Verify) == 0 {
			t.Fatalf("%s 没有验收判据结论：%+v", c.ID, c)
		}
		for _, v := range c.Verify {
			if v.Kind == "" || v.Detail == "" {
				t.Fatalf("%s 的 verify 结论字段不全：%+v", c.ID, v)
			}
			if v.OK {
				t.Fatalf("替身里没装任何东西，%s 的 %s 判据不该通过：%+v", c.ID, v.Kind, v)
			}
		}
	}

	// 反证：必需组件都在位时 requiredMissing 归零。
	ok := &fakeDetector{presentBinaries: map[string]string{
		"ai-stationd": "/usr/local/bin/ai-stationd",
	}}
	rep2, err := set.StatusReport(context.Background(), "minimal", ok.detector())
	if err != nil {
		t.Fatalf("探测失败：%v", err)
	}
	if rep2.Summary.RequiredMissing != 0 || rep2.Summary.Present != 1 {
		t.Fatalf("minimal 档装上 ai-stationd 后应没有必需缺失：%+v", rep2.Summary)
	}
}

// TestVerifyKinds 逐条守住判据语义（契约 §13 的 verify[]）：tcp / http / command，
// 包括「状态码对但响应体不对」「退出码不是期望值」这两种容易含糊的情况。
func TestVerifyKinds(t *testing.T) {
	fake := &fakeDetector{
		openPorts:  map[string]bool{"127.0.0.1:7777": true},
		httpStatus: map[string]int{"http://127.0.0.1:7777/api/health": 200},
		httpBody:   map[string]string{"http://127.0.0.1:7777/api/health": `{"ok":true}`},
	}
	d := fake.detector()
	got := d.Verify(context.Background(), []Check{
		{Kind: "tcp", Port: 7777},
		{Kind: "tcp", Port: 7788},
		{Kind: "http", URL: "http://127.0.0.1:7777/api/health", ExpectStatus: 200, BodyContains: `"ok":true`},
		{Kind: "http", URL: "http://127.0.0.1:7777/api/health", ExpectStatus: 204},
		{Kind: "http", URL: "http://127.0.0.1:7777/api/health", ExpectStatus: 200, BodyContains: "FAR_MARKER"},
		{Kind: "command", Argv: []string{"restic", "version"}, ExpectExit: 0},
	}, true)
	want := []bool{true, false, true, false, false, true}
	if len(got) != len(want) {
		t.Fatalf("判据条数=%d，期望 %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].OK != w {
			t.Fatalf("第 %d 条（%s）ok=%v，期望 %v：%+v", i+1, got[i].Kind, got[i].OK, w, got[i])
		}
	}
	if !strings.Contains(got[4].Detail, "FAR_MARKER") {
		t.Fatalf("响应体不含关键片段时 detail 要点明：%+v", got[4])
	}
	// command 判据跑的就是配方里那份 argv，原样透传，没有 shell 解释。
	if strings.Join(fake.lastArgv, " ") != "restic version" {
		t.Fatalf("argv 必须原样执行，实际 %v", fake.lastArgv)
	}
}

// TestVerifyRefusesUserCommand 守住第二道闸门：即使配方走到了执行阶段，
// 只要来源不是内置，command 判据也绝不起子进程，并如实说明为什么。
func TestVerifyRefusesUserCommand(t *testing.T) {
	fake := &fakeDetector{}
	d := fake.detector()
	got := d.Verify(context.Background(), []Check{
		{Kind: "command", Argv: []string{"rm", "-rf", "/"}},
		{Kind: "tcp", Port: 7777},
	}, false) // allowCommand=false = 用户配方
	if len(got) != 2 {
		t.Fatalf("判据条数=%d，期望 2", len(got))
	}
	if got[0].OK {
		t.Fatalf("用户配方的 command 判据不许判成通过：%+v", got[0])
	}
	if !strings.Contains(got[0].Detail, "用户配方不允许 command 判据") {
		t.Fatalf("detail 要说清来源规则，实际 %q", got[0].Detail)
	}
	if fake.runCalls != 0 {
		t.Fatalf("用户配方的 command 判据不许起子进程，实际跑了 %d 次", fake.runCalls)
	}
	if len(fake.lastArgv) != 0 {
		t.Fatalf("不该有任何 argv 被执行，实际 %v", fake.lastArgv)
	}
	// 非 command 的判据不受影响
	if fake.dialCalls == 0 {
		t.Fatal("tcp 判据应当照常探测")
	}
}

// TestVerifyCommandExit 用真进程守住「退出码不是期望值就是没验收过」，
// 并确认跑不起来（ENOENT）与跑完非零是两种不同的结论。
func TestVerifyCommandExit(t *testing.T) {
	d := NewDetector() // 生产实现：真的跑固定 argv，用来看退出码
	d.Timeout = time.Second
	cases := []struct {
		name   string
		check  Check
		want   bool
		detail string
	}{
		{"退出码 0", Check{Kind: "command", Argv: []string{"true"}, ExpectExit: 0}, true, "退出码 0"},
		{"非零退出", Check{Kind: "command", Argv: []string{"false"}, ExpectExit: 0}, false, "退出码 1"},
		{"期望非零退出", Check{Kind: "command", Argv: []string{"false"}, ExpectExit: 1}, true, "退出码 1"},
		{"命令不存在", Check{Kind: "command", Argv: []string{"ai-station-test-no-such-binary"}}, false, "跑不起来"},
	}
	for _, c := range cases {
		got := d.Verify(context.Background(), []Check{c.check}, true)[0]
		if got.OK != c.want {
			t.Fatalf("%s：ok=%v，期望 %v（%+v）", c.name, got.OK, c.want, got)
		}
		if !strings.Contains(got.Detail, c.detail) {
			t.Fatalf("%s：detail=%q，应含 %q", c.name, got.Detail, c.detail)
		}
	}
}

// TestStatusCacheTTL 守住缓存：同一 key 在 TTL 内不再探测，换 key 或过期后重探。
func TestStatusCacheTTL(t *testing.T) {
	set, err := Load()
	if err != nil {
		t.Fatalf("内置配方加载失败：%v", err)
	}
	fake := &fakeDetector{}
	sv := &Service{Detector: fake.detector(), TTL: 10 * time.Second}
	ctx := context.Background()

	first, err := sv.Status(ctx, set, DefaultStackID, "orca")
	if err != nil {
		t.Fatalf("探测失败：%v", err)
	}
	if sv.ProbeCount() != 1 {
		t.Fatalf("首轮探测计数=%d，期望 1", sv.ProbeCount())
	}
	calls := fake.lookPathCalls
	if calls == 0 {
		t.Fatal("探针一次都没被调用，测试前提不成立")
	}

	second, err := sv.Status(ctx, set, DefaultStackID, "orca")
	if err != nil {
		t.Fatalf("探测失败：%v", err)
	}
	if sv.ProbeCount() != 1 || fake.lookPathCalls != calls {
		t.Fatalf("缓存期内又探了一次：probes=%d lookPath=%d（原 %d）", sv.ProbeCount(), fake.lookPathCalls, calls)
	}
	if first != second {
		t.Fatal("缓存命中应返回同一份结论")
	}

	// 换 key（例如换了 --recipes）必须重探。
	if _, err := sv.Status(ctx, set, DefaultStackID, "orca\x00/tmp/other"); err != nil {
		t.Fatalf("探测失败：%v", err)
	}
	if sv.ProbeCount() != 2 {
		t.Fatalf("换 key 后应重探：probes=%d", sv.ProbeCount())
	}

	// 过期后重探：把时间戳拨回 TTL 之前。
	sv.mu.Lock()
	sv.cacheAt = time.Now().Add(-2 * DefaultStatusTTL)
	sv.mu.Unlock()
	if _, err := sv.Status(ctx, set, DefaultStackID, "orca\x00/tmp/other"); err != nil {
		t.Fatalf("探测失败：%v", err)
	}
	if sv.ProbeCount() != 3 {
		t.Fatalf("过期后应重探：probes=%d", sv.ProbeCount())
	}
}
