package links

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const exampleJSON = `{
  "groups": [
    {
      "id": "workstation",
      "title": "工作站核心",
      "items": [
        {"id": "orca", "name": "Orca 工作台", "url": "https://orca.example.com", "icon": "terminal", "desc": "编排", "healthUrl": "https://orca.example.com/health", "shortcut": "Ctrl+1"}
      ]
    }
  ]
}`

func newStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	ex := filepath.Join(dir, "links.example.json")
	if err := os.WriteFile(ex, []byte(exampleJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return &Store{Path: filepath.Join(dir, "links.local.json"), ExamplePath: ex}
}

func TestGetFallsBackToExample(t *testing.T) {
	s := newStore(t)
	f, err := s.Get()
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if len(f.Groups) != 1 || f.Groups[0].Items[0].ID != "orca" {
		t.Fatalf("未回退到示例: %+v", f)
	}
	if _, err := os.Stat(s.Path); err == nil {
		t.Fatal("GET 不应创建用户配置文件")
	}
}

func TestGetEmptyWhenNothingExists(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "none.json"), ExamplePath: filepath.Join(t.TempDir(), "none-example.json")}
	f, err := s.Get()
	if err != nil {
		t.Fatalf("缺失文件不应报错: %v", err)
	}
	if f.Groups == nil || len(f.Groups) != 0 {
		t.Fatalf("应为空数组而非 nil: %+v", f)
	}
}

func TestPutRoundTrip(t *testing.T) {
	s := newStore(t)
	body := []byte(`{"groups":[{"id":"g1","title":"组一","items":[{"id":"a","name":"A","url":"https://a.example.com"}]}]}`)
	f, err := s.Put(body)
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if len(f.Groups) != 1 {

		t.Fatalf("返回值异常: %+v", f)
	}
	// 落盘内容必须是合法且缩进过的 JSON，权限 0644。
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	var disk File
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("落盘不是合法 JSON: %v", err)
	}
	if !strings.Contains(string(raw), "\n  \"groups\"") {
		t.Fatalf("落盘应为缩进 JSON: %s", raw)
	}
	fi, err := os.Stat(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("权限应为 0644，实际 %o", fi.Mode().Perm())
	}
	// 再读应拿到刚写入的内容而不是示例。
	again, err := s.Get()
	if err != nil || len(again.Groups) != 1 || again.Groups[0].ID != "g1" {
		t.Fatalf("回读失败: %+v %v", again, err)
	}
	// 不应残留临时文件。
	entries, _ := os.ReadDir(filepath.Dir(s.Path))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".links-") {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
}

func TestPutRejectsInvalid(t *testing.T) {
	s := newStore(t)
	cases := map[string]string{
		"非 JSON":        `{oops`,
		"空分组":           `{"groups":[]}`,
		"缺 group id":    `{"groups":[{"title":"t","items":[]}]}`,
		"缺 name":        `{"groups":[{"id":"g","title":"t","items":[{"id":"a","url":"https://a.example.com"}]}]}`,
		"javascript 协议": `{"groups":[{"id":"g","title":"t","items":[{"id":"a","name":"A","url":"javascript:alert(1)"}]}]}`,
		"无主机":           `{"groups":[{"id":"g","title":"t","items":[{"id":"a","name":"A","url":"https://"}]}]}`,
		"未知字段":          `{"groups":[{"id":"g","title":"t","items":[]}],"extra":1}`,
		"重复 id":         `{"groups":[{"id":"g","title":"t","items":[{"id":"a","name":"A","url":"https://x.example.com"},{"id":"a","name":"B","url":"https://y.example.com"}]}]}`,
	}
	for name, body := range cases {
		if _, err := s.Put([]byte(body)); err == nil {
			t.Fatalf("%s 应当被拒绝", name)
		}
	}
	if _, err := os.Stat(s.Path); err == nil {
		t.Fatal("被拒绝的请求不应落盘")
	}
}

func TestPutWithoutPath(t *testing.T) {
	s := &Store{}
	if _, err := s.Put([]byte(exampleJSON)); err == nil {
		t.Fatal("未配置路径应报错")
	}
}
