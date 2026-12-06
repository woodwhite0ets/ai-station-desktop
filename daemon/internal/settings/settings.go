// Package settings 定义 ai-stationd 的运行时配置。
//
// 加载顺序（后者覆盖前者）：
//  1. 内置默认值（只有通用值：回环地址、/ 挂载点、wg0 接口名）
//  2. 配置文件 JSON（默认 ~/.config/ai-station/config.json，可用 --config 或 AI_STATION_CONFIG 指定）
//  3. 环境变量
//
// 源码里不存在任何个人路径、真实域名或 IP：服务清单、自检命令这些
// 「每台机器都不一样」的项默认留空，由 --init 生成模板后由使用者填写。
package settings

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed assets/config.example.json
var exampleConfig []byte

//go:embed assets/links.example.json
var exampleLinks []byte

// ExampleConfig / ExampleLinks 返回内置样例（可写盘给使用者改）。
func ExampleConfig() []byte { return append([]byte(nil), exampleConfig...) }
func ExampleLinks() []byte  { return append([]byte(nil), exampleLinks...) }

// Config 是完整的运行时配置。字段名即配置文件里的键名。
type Config struct {
	// Addr 监听地址。对外由本机反向代理暴露时保持 127.0.0.1。
	Addr string `json:"addr"`
	// Token 设置后除 /api/health 外都要 Bearer；为空时只允许回环访问。
	Token string `json:"token"`
	// ServicesPath 服务清单 JSON 路径（字段结构见 docs/API-CONTRACT.md）。
	ServicesPath string `json:"servicesPath"`
	// LinksPath 快捷链接用户配置路径（不存在时回落到内置样例）。
	LinksPath string `json:"linksPath"`
	// WGInterface WireGuard 接口名。
	WGInterface string `json:"wgInterface"`
	// WGPeerNames 公钥到设备名的映射，便于在界面上显示 ipad / laptop 这类名字。
	WGPeerNames map[string]string `json:"wgPeerNames"`
	// SelftestBin 自检命令（留空则不提供自检能力）。
	SelftestBin string `json:"selftestBin"`
	// SelftestArgs 自检命令参数，默认 --json。
	SelftestArgs []string `json:"selftestArgs"`
	// SelftestTimeout 单次自检超时，形如 "180s"。
	SelftestTimeout string `json:"selftestTimeout"`
	// DiskMounts 要展示水位的挂载点。
	DiskMounts []string `json:"diskMounts"`
	// AllowedOrigins CORS 白名单，同时是 POST /api/actions/* 的 Origin 访问控制
	// （契约 §11）：走反代/web 预览访问界面时必须填网页 Origin，否则动作接口 403。
	AllowedOrigins []string `json:"allowedOrigins"`

	// Path 实际读取的配置文件路径（空表示用的是纯默认值）。
	Path string `json:"-"`
	// Warnings 收集加载过程中的可诊断问题，启动时打进日志。
	Warnings []string `json:"-"`

	selftestTimeoutDur time.Duration
}

// DefaultPath 返回默认配置文件路径：$AI_STATION_CONFIG > $XDG_CONFIG_HOME/ai-station/config.json。
func DefaultPath() string {
	if p := strings.TrimSpace(os.Getenv("AI_STATION_CONFIG")); p != "" {
		return p
	}
	return filepath.Join(configHome(), "config.json")
}

func configHome() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "ai-station")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "ai-station"
	}
	return filepath.Join(home, ".config", "ai-station")
}

// Defaults 只有通用默认值，不含任何个人路径。
func Defaults() Config {
	return Config{
		Addr:            "127.0.0.1:7777",
		WGInterface:     "wg0",
		WGPeerNames:     map[string]string{},
		SelftestArgs:    []string{"--json"},
		SelftestTimeout: "180s",
		DiskMounts:      []string{"/"},
		AllowedOrigins:  []string{},
		LinksPath:       filepath.Join(configHome(), "links.json"),
	}
}

// Load 按「默认值 → 配置文件 → 环境变量」装配配置。
func Load(path string) (Config, error) {
	cfg := Defaults()
	if path == "" {
		path = DefaultPath()
	}

	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		cfg.Path = path
		// 配置文件里只写关心的键；缺省键保留默认值。
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return cfg, fmt.Errorf("配置文件 %s 不是合法 JSON: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		cfg.Warnings = append(cfg.Warnings,
			fmt.Sprintf("没有配置文件 %s：当前使用内置默认值，服务清单与自检命令为空。跑 `ai-stationd --init` 生成模板。", path))
	default:
		return cfg, fmt.Errorf("读取配置文件失败: %w", err)
	}

	// 配置文件里写空值表示「用默认」，不能把默认值清掉
	// （曾经的空路径事故：linksPath 写成 "" 直接让快捷链接恒为空）。
	def := Defaults()
	if strings.TrimSpace(cfg.LinksPath) == "" {
		cfg.LinksPath = def.LinksPath
	}
	if strings.TrimSpace(cfg.WGInterface) == "" {
		cfg.WGInterface = def.WGInterface
	}
	if len(cfg.DiskMounts) == 0 {
		cfg.DiskMounts = def.DiskMounts
	}
	if len(cfg.SelftestArgs) == 0 {
		cfg.SelftestArgs = def.SelftestArgs
	}
	if cfg.WGPeerNames == nil {
		cfg.WGPeerNames = map[string]string{}
	}

	applyEnv(&cfg)
	return cfg, cfg.Validate()
}

// Validate 校验配置并补全可推导的默认值。
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Addr) == "" {
		return errors.New("addr 不能为空")
	}
	if c.SelftestTimeout == "" {
		c.SelftestTimeout = "180s"
	}
	d, err := time.ParseDuration(c.SelftestTimeout)
	if err != nil || d <= 0 {
		return fmt.Errorf("selftestTimeout 非法: %q（形如 180s）", c.SelftestTimeout)
	}
	c.selftestTimeoutDur = d
	if c.WGPeerNames == nil {
		c.WGPeerNames = map[string]string{}
	}
	if c.SelftestArgs == nil {
		c.SelftestArgs = []string{"--json"}
	}
	return nil
}

// SelftestTimeoutDuration 返回解析后的超时。
func (c Config) SelftestTimeoutDuration() time.Duration {
	if c.selftestTimeoutDur > 0 {
		return c.selftestTimeoutDur
	}
	return 180 * time.Second
}

// HasSelftest 表示是否配置了自检命令。
func (c Config) HasSelftest() bool { return strings.TrimSpace(c.SelftestBin) != "" }

// Dir 返回配置目录：配置文件的目录；没有配置文件时用默认目录。
// 动作审计日志（契约 §11）写在这里。
func (c Config) Dir() string {
	if p := strings.TrimSpace(c.Path); p != "" {
		return filepath.Dir(p)
	}
	return filepath.Dir(DefaultPath())
}

// ManifestPath 返回生效的服务清单路径：配置了 servicesPath 就用它，
// 否则用默认路径 <配置目录>/services.json（PUT /api/manifest 会写到这里，
// 不需要先手动创建文件）。契约见 docs/API-CONTRACT.md §9。
func (c Config) ManifestPath() string {
	if p := strings.TrimSpace(c.ServicesPath); p != "" {
		return p
	}
	return filepath.Join(configHome(), "services.json")
}

func applyEnv(c *Config) {
	set := func(dst *string, key string) {
		if v, ok := os.LookupEnv(key); ok {
			*dst = strings.TrimSpace(v)
		}
	}
	set(&c.Addr, "AI_STATION_ADDR")
	set(&c.Token, "AI_STATION_TOKEN")
	set(&c.ServicesPath, "SERVICES_JSON_PATH")
	set(&c.LinksPath, "LINKS_JSON_PATH")
	set(&c.WGInterface, "WG_INTERFACE")
	set(&c.SelftestBin, "SELFTEST_BIN")
	set(&c.SelftestTimeout, "SELFTEST_TIMEOUT")

	if v, ok := os.LookupEnv("SELFTEST_ARGS"); ok {
		c.SelftestArgs = splitFields(v)
	}
	if v, ok := os.LookupEnv("DISK_MOUNTS"); ok {
		c.DiskMounts = splitCSV(v)
	}
	if v, ok := os.LookupEnv("AI_STATION_ALLOWED_ORIGINS"); ok {
		c.AllowedOrigins = splitCSV(v)
	}
	if v, ok := os.LookupEnv("WG_PEER_NAMES"); ok {
		names := map[string]string{}
		if json.Unmarshal([]byte(v), &names) == nil {
			c.WGPeerNames = names
		}
	}
}

func splitCSV(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitFields(s string) []string {
	out := []string{}
	for _, p := range strings.Fields(s) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Init 在 dir 下生成 config.json 与 links.json（已存在的不覆盖），返回两个路径与实际写入情况。
func Init(dir string) (configPath, linksPath string, created []string, err error) {
	if dir == "" {
		dir = configHome()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", nil, err
	}
	configPath = filepath.Join(dir, "config.json")
	linksPath = filepath.Join(dir, "links.json")

	for _, item := range []struct {
		path string
		data []byte
	}{
		{configPath, ExampleConfig()},
		{linksPath, ExampleLinks()},
	} {
		if _, statErr := os.Stat(item.path); statErr == nil {
			continue
		}
		// 配置里可能存 token，权限收紧到 0600。
		if writeErr := os.WriteFile(item.path, item.data, 0o600); writeErr != nil {
			return "", "", created, writeErr
		}
		created = append(created, item.path)
	}
	return configPath, linksPath, created, nil
}

// LinksExample 供 daemon 在用户 links.json 缺失时回落使用。
func LinksExample() []byte { return ExampleLinks() }
