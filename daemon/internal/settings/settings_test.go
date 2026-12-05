package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultsHaveNoPersonalPaths(t *testing.T) {
	cfg := Defaults()
	if cfg.ServicesPath != "" {
		t.Fatalf("服务清单默认应为空（由使用者配置），得到 %q", cfg.ServicesPath)
	}
	if cfg.SelftestBin != "" {
		t.Fatalf("自检命令默认应为空，得到 %q", cfg.SelftestBin)
	}
	if cfg.Token != "" {
		t.Fatal("token 默认必须为空")
	}
	if cfg.Addr != "127.0.0.1:7777" {
		t.Fatalf("默认监听地址异常: %q", cfg.Addr)
	}
	if len(cfg.AllowedOrigins) != 0 {
		t.Fatalf("CORS 默认应为空（同源反代不需要），得到 %v", cfg.AllowedOrigins)
	}
	if !strings.HasSuffix(cfg.LinksPath, "links.json") {
		t.Fatalf("链接配置默认应落在配置目录: %q", cfg.LinksPath)
	}
	for _, v := range []string{cfg.ServicesPath, cfg.SelftestBin, cfg.Addr} {
		if strings.Contains(v, "/data/") || strings.Contains(v, "/home/") {
			t.Fatalf("默认值里出现个人路径: %q", v)
		}
	}
}

func TestLoadMissingFileUsesDefaultsAndWarns(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(filepath.Join(dir, "nope.json"))
	if err != nil {
		t.Fatalf("缺文件不应报错: %v", err)
	}
	if cfg.Path != "" {
		t.Fatalf("未读到文件时 Path 应为空，得到 %q", cfg.Path)
	}
	if len(cfg.Warnings) == 0 || !strings.Contains(cfg.Warnings[0], "--init") {
		t.Fatalf("应提示跑 --init: %v", cfg.Warnings)
	}
	if cfg.SelftestTimeoutDuration().Seconds() != 180 {
		t.Fatalf("默认自检超时异常: %v", cfg.SelftestTimeoutDuration())
	}
}

func TestLoadFileThenEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := map[string]any{
		"addr":            "127.0.0.1:7788",
		"servicesPath":    "/etc/ai-station/services.json",
		"selftestBin":     "/usr/local/bin/selftest",
		"selftestTimeout": "30s",
		"diskMounts":      []string{"/", "/srv"},
		"wgPeerNames":     map[string]string{"PUBKEY=": "ipad"},
	}
	raw, _ := json.Marshal(body)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AI_STATION_ADDR", "127.0.0.1:7799")
	t.Setenv("AI_STATION_TOKEN", "from-env")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	if cfg.Addr != "127.0.0.1:7799" {
		t.Fatalf("环境变量应覆盖文件: %q", cfg.Addr)
	}
	if cfg.Token != "from-env" {
		t.Fatalf("token 应来自环境变量: %q", cfg.Token)
	}
	if cfg.ServicesPath != "/etc/ai-station/services.json" || cfg.SelftestBin == "" {
		t.Fatalf("文件里的值没读到: %+v", cfg)
	}
	if cfg.SelftestTimeoutDuration().Seconds() != 30 {
		t.Fatalf("超时解析失败: %v", cfg.SelftestTimeoutDuration())
	}
	if !cfg.HasSelftest() {
		t.Fatal("配了命令就应返回 true")
	}
	if cfg.WGPeerNames["PUBKEY="] != "ipad" {
		t.Fatalf("对端映射丢失: %+v", cfg.WGPeerNames)
	}
}

func TestEmptyValuesFallBackToDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := `{"addr":"127.0.0.1:7780","linksPath":"","wgInterface":"","diskMounts":[],"selftestArgs":[]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	def := Defaults()
	if cfg.LinksPath != def.LinksPath {
		t.Fatalf("空 linksPath 应回落到默认，得到 %q", cfg.LinksPath)
	}
	if cfg.WGInterface != "wg0" {
		t.Fatalf("空 wgInterface 应回落 wg0，得到 %q", cfg.WGInterface)
	}
	if len(cfg.DiskMounts) != 1 || cfg.DiskMounts[0] != "/" {
		t.Fatalf("空 diskMounts 应回落 [/]，得到 %v", cfg.DiskMounts)
	}
	if len(cfg.SelftestArgs) != 1 || cfg.SelftestArgs[0] != "--json" {
		t.Fatalf("空 selftestArgs 应回落 --json，得到 %v", cfg.SelftestArgs)
	}
}

func TestLoadRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil {
		t.Fatal("非法 JSON 应报错")
	}

	badTimeout := filepath.Join(dir, "timeout.json")
	if err := os.WriteFile(badTimeout, []byte(`{"selftestTimeout":"soon"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(badTimeout); err == nil {
		t.Fatal("非法超时应报错")
	}

	emptyAddr := filepath.Join(dir, "addr.json")
	if err := os.WriteFile(emptyAddr, []byte(`{"addr":"  "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(emptyAddr); err == nil {
		t.Fatal("空地址应报错")
	}
}

func TestInitWritesTemplatesOnce(t *testing.T) {
	dir := t.TempDir()
	cfgPath, linksPath, created, err := Init(dir)
	if err != nil {
		t.Fatalf("init 失败: %v", err)
	}
	if len(created) != 2 {
		t.Fatalf("应生成两个文件，实际 %v", created)
	}

	// 权限收紧：配置里可能放 token
	for _, p := range []string{cfgPath, linksPath} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s 权限应为 0600，实际 %o", p, fi.Mode().Perm())
		}
	}

	// 生成的文件必须能被 Load 接受，且是合法 JSON
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("生成的配置无法加载: %v", err)
	}
	if cfg.Path != cfgPath {
		t.Fatalf("Path 未记录: %q", cfg.Path)
	}
	var probe map[string]any
	raw, err := os.ReadFile(linksPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("生成的 links.json 不是合法 JSON: %v", err)
	}

	// 再跑一次不覆盖用户改动
	userEdit := []byte(`{"addr":"127.0.0.1:7999"}`)
	if err := os.WriteFile(cfgPath, userEdit, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, created, err = Init(dir); err != nil {
		t.Fatal(err)
	}
	if len(created) != 0 {
		t.Fatalf("已存在时不应覆盖: %v", created)
	}
	raw, _ = os.ReadFile(cfgPath)
	if string(raw) != string(userEdit) {
		t.Fatal("用户改动被覆盖了")
	}
}

func TestEmbeddedExamplesAreValid(t *testing.T) {
	var cfg map[string]any
	if err := json.Unmarshal(ExampleConfig(), &cfg); err != nil {
		t.Fatalf("内置配置样例不是合法 JSON: %v", err)
	}
	var linksFile struct {
		Groups []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Items []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				URL  string `json:"url"`
			} `json:"items"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(ExampleLinks(), &linksFile); err != nil {
		t.Fatalf("内置链接样例不是合法 JSON: %v", err)
	}
	// 初始模板刻意是「空分组 + 没有条目」：不发假域名，入口由界面用本机服务生成。
	if len(linksFile.Groups) == 0 {
		t.Fatal("初始模板至少要有一个可写入的分组")
	}
	if len(linksFile.Groups[0].Items) != 0 {
		t.Fatalf("初始模板不应带任何预置链接（否则会点开假域名）: %+v", linksFile.Groups[0].Items)
	}
	// 样例里不允许出现 IP 字面量（域名占位一律用 example.com）
	for _, g := range linksFile.Groups {
		for _, it := range g.Items {
			if strings.Contains(it.URL, "://127.") || strings.Contains(it.URL, "://10.") ||
				strings.Contains(it.URL, "://192.168.") {
				t.Fatalf("样例里出现内网 IP: %s", it.URL)
			}
		}
	}
}
