package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseBothShapes(t *testing.T) {
	obj := []byte(`{"services":[
		{"id":"ssh","kind":"system","unit":"sshd","ports":[{"port":22,"bind":"lan"}],"desc":"SSH"},
		{"id":"wg","kind":"system","unit":"wg-quick@wg0","ports":[]}
	]}`)
	svcs, err := Parse(obj)
	if err != nil {
		t.Fatalf("解析对象形态失败: %v", err)
	}
	if len(svcs) != 2 || svcs[0].ID != "ssh" || svcs[0].Kind != "system" {
		t.Fatalf("解析结果异常: %+v", svcs)
	}
	if got := svcs[0].PortInts(); len(got) != 1 || got[0] != 22 {
		t.Fatalf("PortInts=%v", got)
	}

	arr := []byte(`[{"id":"a","ports":[8080]}]`)
	svcs, err = Parse(arr)
	if err != nil || len(svcs) != 1 {
		t.Fatalf("解析数组形态失败: %v %+v", err, svcs)
	}

	// ports 缺省时应是空数组而不是 null（契约里 ports 一直是数组）。
	svcs, err = Parse([]byte(`{"services":[{"id":"a","kind":"cmd","unit":"a"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if svcs[0].Ports == nil {
		t.Fatal("缺省 ports 应归一成空数组")
	}

	if _, err := Parse([]byte(`{bad json`)); err == nil {
		t.Fatal("非法 JSON 应当报错")
	}
}

func TestPortsHelpers(t *testing.T) {
	raw := PortsFromInts([]int{22, 8080})
	if len(raw) != 2 || string(raw[0]) != "22" || string(raw[1]) != "8080" {
		t.Fatalf("PortsFromInts=%v", raw)
	}
	s := Service{Ports: raw}
	if got := s.PortInts(); !reflect.DeepEqual(got, []int{22, 8080}) {
		t.Fatalf("PortInts=%v", got)
	}
	if got := PortsFromInts(nil); got == nil || len(got) != 0 {
		t.Fatalf("空端口应返回空数组: %#v", got)
	}
}

func TestValidateRules(t *testing.T) {
	base := func() Service {
		return Service{ID: "orca", Kind: "system", Unit: "orca.service", Desc: "编排", Ports: PortsFromInts([]int{7777})}
	}
	tcpProbe := func() *Probe { return &Probe{Type: "tcp", HostPort: "127.0.0.1:7777"} }
	httpProbe := func() *Probe { return &Probe{Type: "http", URL: "http://127.0.0.1:7777/api/health"} }

	cases := []struct {
		name  string
		mut   func(*Service)
		list  func() []Service // 覆盖整份清单（条数类规则）
		field string           // 期望的 field；空表示应当通过
		msg   string           // 期望错误里出现的片段
	}{
		{name: "正常", mut: func(s *Service) { s.Probe = httpProbe() }},
		{name: "desc 可空", mut: func(s *Service) { s.Desc = "" }},
		{name: "ports 可为空", mut: func(s *Service) { s.Ports = []json.RawMessage{} }},
		{name: "组合写法", mut: func(s *Service) {
			s.Ports = []json.RawMessage{json.RawMessage(`22`), json.RawMessage(`{"port":443,"bind":"public"}`)}
		}},
		{name: "空清单", list: func() []Service { return nil }, field: "services", msg: "至少"},
		{
			name: "超过 200 条",
			list: func() []Service {
				out := make([]Service, MaxServices+1)
				for i := range out {
					out[i] = Service{ID: "s" + itoa(i), Kind: "cmd", Unit: "u", Ports: []json.RawMessage{}}
				}
				return out
			},
			field: "services", msg: "200",
		},
		{name: "id 为空", mut: func(s *Service) { s.ID = "" }, field: "services[0].id", msg: "缺少 id"},
		{name: "id 非法", mut: func(s *Service) { s.ID = "Orca" }, field: "services[0].id", msg: "不合法"},
		{name: "id 太长", mut: func(s *Service) { s.ID = strings.Repeat("a", 65) }, field: "services[0].id", msg: "不合法"},
		{name: "kind 非法", mut: func(s *Service) { s.Kind = "container" }, field: "services[0].kind", msg: "不支持"},
		{name: "unit 为空", mut: func(s *Service) { s.Unit = "" }, field: "services[0].unit", msg: "缺少 unit"},
		{name: "unit 太长", mut: func(s *Service) { s.Unit = strings.Repeat("u", 201) }, field: "services[0].unit", msg: "太长"},
		{name: "desc 太长", mut: func(s *Service) { s.Desc = strings.Repeat("描", 81) }, field: "services[0].desc", msg: "太长"},
		{
			name: "ports 超过 8 个",
			mut: func(s *Service) {
				s.Ports = PortsFromInts([]int{1, 2, 3, 4, 5, 6, 7, 8, 9})
			},
			field: "services[0].ports", msg: "最多 8 个",
		},
		{name: "端口为 0", mut: func(s *Service) { s.Ports = PortsFromInts([]int{0}) }, field: "services[0].ports[0]", msg: "不是合法端口"},
		{name: "端口越界", mut: func(s *Service) { s.Ports = PortsFromInts([]int{70000}) }, field: "services[0].ports[0]", msg: "不是合法端口"},
		{name: "端口是字符串", mut: func(s *Service) { s.Ports = []json.RawMessage{json.RawMessage(`"22"`)} }, field: "services[0].ports[0]", msg: "不是合法端口"},
		{name: "对象端口越界", mut: func(s *Service) { s.Ports = []json.RawMessage{json.RawMessage(`{"port":70000}`)} }, field: "services[0].ports[0]", msg: "不是合法端口"},
		{name: "bind 非法", mut: func(s *Service) { s.Ports = []json.RawMessage{json.RawMessage(`{"port":443,"bind":"wan"}`)} }, field: "services[0].ports[0].bind", msg: "只允许 lan / local / public"},
		{name: "bind 合法 local", mut: func(s *Service) { s.Ports = []json.RawMessage{json.RawMessage(`{"port":6768,"bind":"local"}`)} }},
		{name: "bind 合法 lan", mut: func(s *Service) { s.Ports = []json.RawMessage{json.RawMessage(`{"port":22,"bind":"lan"}`)} }},
		{name: "探针类型 cmd 被拒", mut: func(s *Service) { s.Probe = &Probe{Type: "cmd"} }, field: "services[0].probe.type", msg: "只允许 http 与 tcp"},
		{name: "探针类型未知被拒", mut: func(s *Service) { s.Probe = &Probe{Type: "ping"} }, field: "services[0].probe.type", msg: "只允许 http 与 tcp"},
		{name: "超时过小", mut: func(s *Service) { p := tcpProbe(); p.TimeoutMs = 499; s.Probe = p }, field: "services[0].probe.timeoutMs", msg: "超出范围"},
		{name: "超时过大", mut: func(s *Service) { p := tcpProbe(); p.TimeoutMs = 10001; s.Probe = p }, field: "services[0].probe.timeoutMs", msg: "超出范围"},
		{name: "http url 为空", mut: func(s *Service) { s.Probe = &Probe{Type: "http"} }, field: "services[0].probe.url", msg: "为空"},
		{name: "http url 协议不对", mut: func(s *Service) { s.Probe = &Probe{Type: "http", URL: "file:///etc/passwd"} }, field: "services[0].probe.url", msg: "http://"},
		{name: "http url 缺主机", mut: func(s *Service) { s.Probe = &Probe{Type: "http", URL: "http:///health"} }, field: "services[0].probe.url", msg: "主机名"},
		{name: "http 正常", mut: func(s *Service) { s.Probe = httpProbe() }},
		{name: "tcp hostPort 为空", mut: func(s *Service) { s.Probe = &Probe{Type: "tcp"} }, field: "services[0].probe.hostPort", msg: "为空"},
		{name: "tcp hostPort 没端口", mut: func(s *Service) { s.Probe = &Probe{Type: "tcp", HostPort: "127.0.0.1"} }, field: "services[0].probe.hostPort", msg: "host:port"},
		{name: "tcp 端口非法", mut: func(s *Service) { s.Probe = &Probe{Type: "tcp", HostPort: "127.0.0.1:70000"} }, field: "services[0].probe.hostPort", msg: "不合法"},
		{
			name: "expect.status 越界",
			mut: func(s *Service) {
				p := httpProbe()
				p.Expect = &Expect{Status: 99}
				s.Probe = p
			},
			field: "services[0].probe.expect.status", msg: "超出范围",
		},
		{
			name: "bodyContains 太长",
			mut: func(s *Service) {
				p := httpProbe()
				p.Expect = &Expect{BodyContains: strings.Repeat("x", 201)}
				s.Probe = p
			},
			field: "services[0].probe.expect.bodyContains", msg: "太长",
		},
		{
			name: "bodyContains 只对 http 有效",
			mut: func(s *Service) {
				p := tcpProbe()
				p.Expect = &Expect{BodyContains: "ok"}
				s.Probe = p
			},
			field: "services[0].probe.expect.bodyContains", msg: "http",
		},
		{
			name: "maxMs 超过 timeoutMs",
			mut: func(s *Service) {
				p := httpProbe()
				p.TimeoutMs = 1000
				p.Expect = &Expect{MaxMs: 2000}
				s.Probe = p
			},
			field: "services[0].probe.expect.maxMs", msg: "不能大于",
		},
		{
			name: "maxMs 默认口径",
			mut: func(s *Service) {
				p := httpProbe() // timeoutMs 缺省 2000
				p.Expect = &Expect{MaxMs: 1500}
				s.Probe = p
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var list []Service
			if c.list != nil {
				list = c.list()
			} else {
				s := base()
				if c.mut != nil {
					c.mut(&s)
				}
				list = []Service{s}
			}
			err := Validate(list)
			if c.field == "" {
				if err != nil {
					t.Fatalf("应当通过，却报错: %v", err)
				}
				return
			}
			ve, ok := err.(*ValidationError)
			if !ok {
				t.Fatalf("应返回 *ValidationError，得到 %v", err)
			}
			if ve.Field != c.field {
				t.Fatalf("field=%q，期望 %q（%s）", ve.Field, c.field, ve.Message)
			}
			if !strings.Contains(ve.Message, c.msg) {
				t.Fatalf("错误信息 %q 不含 %q", ve.Message, c.msg)
			}
		})
	}
}

func TestValidateDuplicateIDReportsSecond(t *testing.T) {
	list := []Service{
		{ID: "orca", Kind: "cmd", Unit: "a", Ports: []json.RawMessage{}},
		{ID: "orca", Kind: "cmd", Unit: "b", Ports: []json.RawMessage{}},
	}
	err := Validate(list)
	ve, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("应返回校验错误: %v", err)
	}
	if ve.Field != "services[1].id" || !strings.Contains(ve.Message, "orca") || !strings.Contains(ve.Message, "重复") {
		t.Fatalf("重复 id 的定位不对: %+v", ve)
	}
}

// 界面保存一次不丢信息：旧清单读入 → 全量写回 → 再读，结论不变；
// 且写出的条目只有 id/kind/unit/ports/desc/probe 六个字段，不再出现 name/port。
func TestSaveKeepsShapeAndBind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	old := `{
  "_comment": "模板说明",
  "services": [
    {"id":"ssh","kind":"system","unit":"sshd","ports":[{"port":22,"bind":"lan"},2222],"desc":"SSH 服务端"},
    {"id":"reverse-proxy","kind":"system","unit":"caddy","ports":[{"port":443,"bind":"public"}],"desc":"反代",
     "probe":{"type":"http","url":"http://127.0.0.1:2019/config/","expect":{"status":200,"maxMs":800},"timeoutMs":1500}},
    {"id":"bare","kind":"cmd","unit":"x"}
  ]
}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	store := &Store{Path: path}

	before, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	// 前端拿到 GET 结果后原样 PUT 回来。
	body, err := json.Marshal(Request{Services: before.Services})
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.Write(body)
	if err != nil {
		t.Fatalf("写回失败: %v", err)
	}
	if res.Count != len(before.Services) {
		t.Fatalf("条数不对: %+v", res)
	}

	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if names := serviceFieldNames(t, written); len(names) != 0 {
		t.Fatalf("写出的条目多出了字段 %v（只允许 id/kind/unit/ports/desc/probe）:\n%s", names, written)
	}
	if !strings.Contains(string(written), `"bind": "lan"`) ||
		!strings.Contains(string(written), `"bind": "public"`) {
		t.Fatalf("ports[].bind 被抹掉了:\n%s", written)
	}
	if !strings.Contains(string(written), `"_comment": "模板说明"`) {
		t.Fatalf("_comment 应保留:\n%s", written)
	}

	after, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !servicesEqual(before.Services, after.Services) {
		t.Fatalf("读入→写回→再读，结论变了:\nbefore=%+v\nafter=%+v", before.Services, after.Services)
	}
}

// serviceFieldNames 返回条目里六个契约字段之外的键名。
func serviceFieldNames(t *testing.T, raw []byte) []string {
	t.Helper()
	var f struct {
		Services []map[string]json.RawMessage `json:"services"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("清单不是合法 JSON: %v", err)
	}
	allowed := map[string]bool{"id": true, "kind": true, "unit": true, "ports": true, "desc": true, "probe": true}
	extra := []string{}
	for _, svc := range f.Services {
		for k := range svc {
			if !allowed[k] {
				extra = append(extra, k)
			}
		}
	}
	return extra
}

// servicesEqual 按 JSON 语义比较（RawMessage 的空白差异不算变化）。
func servicesEqual(a, b []Service) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Kind != b[i].Kind || a[i].Unit != b[i].Unit || a[i].Desc != b[i].Desc {
			return false
		}
		if !reflect.DeepEqual(decodePorts(a[i].Ports), decodePorts(b[i].Ports)) {
			return false
		}
		if string(mustJSON(a[i].Probe)) != string(mustJSON(b[i].Probe)) {
			return false
		}
	}
	return true
}

func decodePorts(raw []json.RawMessage) []any {
	out := make([]any, 0, len(raw))
	for _, r := range raw {
		var v any
		if json.Unmarshal(r, &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func TestStoreWriteAtomicBackupAndComment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	old := `{"_comment":"模板说明","services":[{"id":"old","kind":"cmd","unit":"old","ports":[]}]}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}

	store := &Store{Path: path}
	body := `{"services":[{"id":"new","kind":"system","unit":"new.service","ports":[{"port":7777,"bind":"local"}],"probe":{"type":"tcp","hostPort":"127.0.0.1:1"}}]}`
	res, err := store.Write([]byte(body))
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if res.Count != 1 || res.Path != path || res.Backup != path+".bak" {
		t.Fatalf("回执异常: %+v", res)
	}

	bak, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatalf("备份文件缺失: %v", err)
	}
	if string(bak) != old {
		t.Fatalf("备份内容不是旧文件: %s", bak)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"id": "new"`) || !strings.Contains(string(got), `"_comment": "模板说明"`) {
		t.Fatalf("新内容或 _comment 不对: %s", got)
	}
	// 临时文件不能在目录里残留。
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".write-") {
			t.Fatalf("临时文件残留: %s", e.Name())
		}
	}

	// 再写一次：备份被覆盖成上一版（只保留一份）。
	body2 := `{"services":[{"id":"third","kind":"cmd","unit":"x"}]}`
	if _, err := store.Write([]byte(body2)); err != nil {
		t.Fatal(err)
	}
	bak2, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(bak2) != string(got) {
		t.Fatalf("第二次写入的备份应是上一版内容")
	}
}

func TestStoreRejectsInvalidAndKeepsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	old := `{"services":[{"id":"old","kind":"cmd","unit":"old","ports":[]}]}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	store := &Store{Path: path}
	_, err := store.Write([]byte(`{"services":[{"id":"x","kind":"system","unit":"x","ports":[],"probe":{"type":"cmd","cmd":"rm -rf /"}}]}`))
	ve, ok := err.(*ValidationError)
	if !ok || ve.Field != "services[0].probe.type" {
		t.Fatalf("cmd 探针应在写盘前被拒: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != old {
		t.Fatal("校验失败不能动原文件")
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatal("校验失败不应产生备份")
	}
}

func TestStoreBadJSON(t *testing.T) {
	store := &Store{Path: filepath.Join(t.TempDir(), "services.json")}
	if _, err := store.Write([]byte(`{nan`)); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
	store2 := &Store{}
	if _, err := store2.Write([]byte(`{"services":[]}`)); err == nil {
		t.Fatal("没有路径时应报错")
	}
}

func TestStoreReadMissingIsDiscovered(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	f, err := (&Store{Path: path}).Read()
	if err != nil {
		t.Fatal(err)
	}
	if f.Source != SourceDiscovered || f.Path != path || f.Services == nil || len(f.Services) != 0 {
		t.Fatalf("缺文件时应回落 discovered: %+v", f)
	}
	if f.ReadOnly {
		t.Fatalf("可创建文件的目录不该是只读: %+v", f)
	}
}

func TestStoreReadBadJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	if err := os.WriteFile(path, []byte(`{oops`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Store{Path: path}).Read(); err == nil {
		t.Fatal("坏 JSON 应如实报错")
	}
}

func TestStoreReadOnlyDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	f, err := (&Store{Path: filepath.Join(locked, "services.json")}).Read()
	if err != nil {
		t.Fatal(err)
	}
	if !f.ReadOnly {
		t.Fatalf("不可写目录应标记 readOnly: %+v", f)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// 历史形态：probe 写成 shell 字符串时读作「无探针」，不报错、不执行、保存时被清除。
func TestLegacyStringProbeIsIgnored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	old := `{"services":[
		{"id":"legacy","kind":"cmd","unit":"x","ports":[],"desc":"老条目","probe":"curl -fsS localhost:7777/api/health"},
		{"id":"new","kind":"system","unit":"y","ports":[{"port":443,"bind":"lan"}],"desc":"新条目","probe":{"type":"tcp","hostPort":"127.0.0.1:443"}}
	]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &Store{Path: path}

	f, err := store.Read()
	if err != nil {
		t.Fatalf("旧清单含字符串 probe 不应报错: %v", err)
	}
	if f.Source != SourceFile || len(f.Services) != 2 {
		t.Fatalf("整页不该降级: %+v", f)
	}
	if f.Services[0].Probe != nil {
		t.Fatalf("字符串 probe 应读作无探针: %+v", f.Services[0].Probe)
	}
	if f.Services[1].Probe == nil || f.Services[1].Probe.Type != "tcp" {
		t.Fatalf("其它条目的探针不该受影响: %+v", f.Services[1].Probe)
	}

	// 原样保存：不应报错，也不该把字符串写回去。
	body, err := json.Marshal(Request{Services: f.Services})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Write(body); err != nil {
		t.Fatalf("回灌保存失败: %v", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "curl") {
		t.Fatalf("保存后不该留下字符串探针:\n%s", saved)
	}
	if !strings.Contains(string(saved), `"type": "tcp"`) {
		t.Fatalf("正常探针应保留:\n%s", saved)
	}
}

func TestWriteKeepsFileMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	if err := os.WriteFile(path, []byte(`{"services":[{"id":"a","kind":"cmd","unit":"x","ports":[]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &Store{Path: path}
	if _, err := store.Write([]byte(`{"services":[{"id":"b","kind":"cmd","unit":"y","ports":[]}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + ".bak"} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s 不存在: %v", p, err)
		}
		if got := fi.Mode().Perm(); got != 0o600 {
			t.Fatalf("%s 模式位 = %o，期望 600（保存不能放宽权限）", p, got)
		}
	}

	// 新文件：没有原模式可继承时用 0600。
	fresh := filepath.Join(t.TempDir(), "fresh.json")
	store2 := &Store{Path: fresh}
	if _, err := store2.Write([]byte(`{"services":[{"id":"c","kind":"cmd","unit":"z","ports":[]}]}`)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("新清单模式位 = %o，期望 600", got)
	}
}

// 读侧一律宽容：{"cmd": "…"} 与 {"type": "cmd"} 两种历史对象形态都读作「无探针」，
// 不报错、不执行；写侧（PUT 显式传 type=cmd）仍然 400。
func TestLegacyObjectProbeIsIgnored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	old := `{"services":[
		{"id":"legacy-cmd","kind":"cmd","unit":"x","ports":[],"desc":"shell 形态","probe":{"cmd":"rm -rf /"}},
		{"id":"typed-cmd","kind":"system","unit":"y","ports":[],"desc":"类型形态","probe":{"type":"cmd"}},
		{"id":"good","kind":"system","unit":"z","ports":[{"port":443,"bind":"lan"}],"desc":"正常","probe":{"type":"tcp","hostPort":"127.0.0.1:443"}}
	]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &Store{Path: path}

	f, err := store.Read()
	if err != nil {
		t.Fatalf("含历史对象 probe 的清单不应报错: %v", err)
	}
	if len(f.Services) != 3 {
		t.Fatalf("整页不该降级: %+v", f)
	}
	for _, i := range []int{0, 1} {
		if f.Services[i].Probe != nil {
			t.Fatalf("第 %d 条的 probe 应读作无探针: %+v", i+1, f.Services[i].Probe)
		}
	}
	if f.Services[2].Probe == nil || f.Services[2].Probe.Type != "tcp" {
		t.Fatalf("其它条目的探针不该受影响: %+v", f.Services[2].Probe)
	}

	// 原样回灌 200，落盘里没有 cmd / rm -rf。
	body, err := json.Marshal(Request{Services: f.Services})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Write(body); err != nil {
		t.Fatalf("回灌保存失败: %v", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"rm -rf", `"type": "cmd"`} {
		if strings.Contains(string(saved), forbidden) {
			t.Fatalf("保存后不该留下 %q:\n%s", forbidden, saved)
		}
	}
	if !strings.Contains(string(saved), `"type": "tcp"`) {
		t.Fatalf("正常探针应保留:\n%s", saved)
	}

	// 写侧不变：显式 PUT type=cmd 仍 400。
	if _, err := store.Write([]byte(`{"services":[{"id":"x","kind":"system","unit":"x","ports":[],"probe":{"type":"cmd"}}]}`)); err == nil {
		t.Fatal("PUT type=cmd 必须被拒")
	}
}
