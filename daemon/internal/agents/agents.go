// Package agents 读「agent 配置配方」：怎么把本机已装的 agent 接到模型网关上。
//
// 装配只到「装包」是不够的——装完 agent 之后它并不会指向网关。这一包定义的是
// **接线形状**（写到哪个文件、改哪个键、值从网关的哪一项来），M6 才真正落盘。
//
// 与 package stack 同一套规矩：
//
//   - 配方是**数据不是代码**：只有格式枚举、点号路径和两种网关占位符，没有 shell 字符串；
//   - 来源决定执行能力：内置配方（随二进制分发）可以带 verify.kind=command，
//     用户目录里的 agent 配方只能是数据，带 command 一律拒绝；
//   - **网关 key 绝不进日志、不进 plan 输出**：凡是值里含 {{gateway.key}} 的键，
//     对外只显示打码后的值（见 Redacted）。
package agents

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

//go:embed assets/*.json
var builtin embed.FS

// SchemaVersion 是 agent 配方格式版本。不认识的版本直接拒绝，不猜。
const SchemaVersion = 1

// 合法的配置合并方式。每一种都对应 M6 里一段要单独审的代码，所以这张表要短。
const (
	FormatJSONMerge = "json-merge"
	FormatTOMLMerge = "toml-merge"
	FormatYAMLMerge = "yaml-merge"
	FormatEnvAppend = "env-append"
)

// 网关占位符：装配时由 M6 从 magpie 读出后填充。
//
// **只允许这两个**。多一种占位符就等于多一条「从别处取一个值写进用户的配置文件」的路径，
// 那是不该由数据文件开的口子；其它 {{…}} 在加载阶段就整份拒绝。
const (
	PlaceholderBaseURL = "{{gateway.baseUrl}}"
	PlaceholderKey     = "{{gateway.key}}"
)

// RedactedValue 是含 key 的值对外的样子。plan 输出、日志、界面都只显示它。
const RedactedValue = "***"

// Agent 是一份 agent 配置配方：怎么认出它、往哪个文件写哪些键、写完怎么验。
type Agent struct {
	SchemaVersion int       `json:"schemaVersion"`
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	Desc          string    `json:"desc"`
	Detect        Detect    `json:"detect"`
	Configure     Configure `json:"configure"`
	Verify        []Check   `json:"verify"`
	Notes         string    `json:"notes"`

	// Builtin 标记配方来自哪里：true = 随二进制分发的内置配置，false = 用户目录里的。
	// 与 stack.Recipe 同一口径：用户配方只能是数据，不允许 command 判据。
	Builtin bool   `json:"-"`
	File    string `json:"-"` // 出错时用来指认是哪份文件
}

// Detect 说清「本机装没装这个 agent」。只做只读查找，不执行任何东西。
type Detect struct {
	Binary   string   `json:"binary"`   // PATH 里的可执行名
	Binaries []string `json:"binaries"` // 绝对路径或 ~ 开头的候选（PATH 之外的常见安装位置）
}

// Configure 是一份「合并指令」：格式 + 目标文件 + 要设的键。
type Configure struct {
	Format string            `json:"format"`
	Path   string            `json:"path"`
	Set    map[string]string `json:"set"`
}

// Check 是配置写完后的验收判据。v1 两种：
//
//   - command  ：跑一条固定 argv（不走 shell），**只允许内置配方**；
//   - presence ：目标配置文件存在（只看文件在不在，不解析内容）。
//
// 用户目录里的配方只能用 presence：它是数据，不许定义 argv。
type Check struct {
	Kind       string   `json:"kind"`
	Argv       []string `json:"argv"`
	ExpectExit int      `json:"expectExit"`
}

// Set 是一次加载的结果：内置 + 用户目录里的 agent 配方。
type Set struct {
	Agents []*Agent
}

// ValidationError 逐条指出第一个不合规的地方，便于用户对照修。
type ValidationError struct {
	File  string
	Field string
	Msg   string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s %s", e.File, e.Field, e.Msg)
}

var (
	idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	// 点号路径：每段非空，只允许字母数字下划线连字符。
	keyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
	// env-append 的键就是环境变量名本身：单段、不能有点号（写成 a.b 会被当成名字含点的变量）
	envNamePattern     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholderPattern = regexp.MustCompile(`\{\{[^{}]*\}\}`)
)

// Load 先读内置 agent 配方，再按顺序读用户目录（同 id 视为重复，直接拒绝）。
//
// 用户目录不存在不算错误——「没装额外的 agent」是常态。
func Load(userDirs ...string) (*Set, error) {
	set := &Set{}
	if err := set.loadFS(builtin, "assets", "内置"); err != nil {
		return nil, err
	}
	for _, dir := range userDirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		st, err := os.Stat(dir)
		if err != nil || !st.IsDir() {
			return nil, &ValidationError{File: dir, Field: "dir", Msg: "agent 配方目录不可用"}
		}
		if err := set.loadDir(dir); err != nil {
			return nil, err
		}
	}
	if err := set.validate(); err != nil {
		return nil, err
	}
	sort.Slice(set.Agents, func(i, j int) bool { return set.Agents[i].ID < set.Agents[j].ID })
	return set, nil
}

func (s *Set) loadFS(fsys embed.FS, dir, label string) error {
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := fsys.ReadFile(filepath.ToSlash(filepath.Join(dir, e.Name())))
		if err != nil {
			return err
		}
		if err := s.addBytes(label+":"+e.Name(), b, true); err != nil {
			return err
		}
	}
	return nil
}

func (s *Set) loadDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := s.addBytes(path, b, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *Set) addBytes(file string, b []byte, builtinSrc bool) error {
	var a Agent
	if err := json.Unmarshal(b, &a); err != nil {
		return &ValidationError{File: file, Field: "json", Msg: err.Error()}
	}
	if a.SchemaVersion != SchemaVersion {
		return &ValidationError{File: file, Field: "schemaVersion", Msg: fmt.Sprintf("只认 %d，实际 %d", SchemaVersion, a.SchemaVersion)}
	}
	a.Builtin = builtinSrc
	a.File = file
	s.Agents = append(s.Agents, &a)
	return nil
}

func (s *Set) validate() error {
	seen := map[string]string{} // id → 第一次出现的文件
	for _, a := range s.Agents {
		if err := a.validate(); err != nil {
			return err
		}
		if first, ok := seen[a.ID]; ok {
			return &ValidationError{File: a.File, Field: "id", Msg: "id 重复：「" + a.ID + "」已在 " + first + " 出现过"}
		}
		seen[a.ID] = a.File
		// 契约：执行能力的边界由来源决定。用户目录里的 agent 配方只能是数据。
		if !a.Builtin {
			for i, c := range a.Verify {
				if c.Kind == "command" {
					return &ValidationError{File: a.File, Field: fmt.Sprintf("verify[%d].kind", i), Msg: ErrCommandNeedsBuiltin}
				}
			}
		}
	}
	return nil
}

// ErrCommandNeedsBuiltin 是用户 agent 配方带 command 判据时的唯一说法。
const ErrCommandNeedsBuiltin = "用户配方不允许 command 判据（只有内置配方可以；执行能力的边界由配方来源决定）"

func (a *Agent) validate() error {
	file := a.ID
	if !idPattern.MatchString(a.ID) {
		return &ValidationError{File: file, Field: "id", Msg: "只允许小写字母、数字和连字符（1–40 字符）"}
	}
	if strings.TrimSpace(a.Title) == "" {
		return &ValidationError{File: file, Field: "title", Msg: "不能为空"}
	}
	if a.Detect.Binary == "" && len(a.Detect.Binaries) == 0 {
		return &ValidationError{File: file, Field: "detect", Msg: "至少给一条判据（binary 或 binaries）"}
	}
	for _, b := range a.Detect.Binaries {
		if !isPathLike(b) {
			return &ValidationError{File: file, Field: "detect.binaries", Msg: "必须是绝对路径或以 ~/ 开头：" + b}
		}
	}
	switch a.Configure.Format {
	case FormatJSONMerge, FormatTOMLMerge, FormatYAMLMerge, FormatEnvAppend:
	default:
		return &ValidationError{File: file, Field: "configure.format", Msg: "只能是 json-merge / toml-merge / yaml-merge / env-append"}
	}
	if !isPathLike(a.Configure.Path) {
		return &ValidationError{File: file, Field: "configure.path", Msg: "必须是绝对路径或以 ~/ 开头：" + a.Configure.Path}
	}
	if strings.Contains(a.Configure.Path, "..") {
		return &ValidationError{File: file, Field: "configure.path", Msg: "不允许出现 ..（不替用户往上层目录写）"}
	}
	if len(a.Configure.Set) == 0 {
		return &ValidationError{File: file, Field: "configure.set", Msg: "至少要有一个要设的键"}
	}
	keys := make([]string, 0, len(a.Configure.Set))
	for k := range a.Configure.Set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if a.Configure.Format == FormatEnvAppend {
			// 环境变量名：单段，不许点号。写 a.b 既不是合法变量名，也会被 M6 当成两段。
			if !envNamePattern.MatchString(k) {
				return &ValidationError{File: file, Field: "configure.set", Msg: "env-append 的键必须是环境变量名（单段，字母/下划线开头，如 GEMINI_API_KEY），不能写点号路径：" + k}
			}
		} else if !keyPattern.MatchString(k) {
			return &ValidationError{File: file, Field: "configure.set", Msg: "键必须是点号路径或单个名字（字母数字下划线连字符）：" + k}
		}
		if err := checkValue(a.Configure.Set[k]); err != nil {
			return &ValidationError{File: file, Field: "configure.set." + k, Msg: err.Msg}
		}
	}
	if len(a.Verify) == 0 {
		return &ValidationError{File: file, Field: "verify", Msg: "至少要有一条验收判据（写完怎么知道接对了）"}
	}
	for i, c := range a.Verify {
		switch c.Kind {
		case "command":
			if len(c.Argv) == 0 {
				return &ValidationError{File: file, Field: fmt.Sprintf("verify[%d].argv", i), Msg: "command 判据要带 argv"}
			}
		case "presence":
			// 没有额外字段：判据就是「configure.path 那个文件在」
		default:
			return &ValidationError{File: file, Field: fmt.Sprintf("verify[%d].kind", i), Msg: "只能是 command / presence"}
		}
	}
	return nil
}

// checkValue 只放行两种网关占位符：其它 {{…}} 一律拒绝，写坏的占位符也拒绝。
func checkValue(v string) *ValidationError {
	for _, p := range placeholderPattern.FindAllString(v, -1) {
		if p != PlaceholderBaseURL && p != PlaceholderKey {
			return &ValidationError{Msg: "只允许 " + PlaceholderBaseURL + " 与 " + PlaceholderKey + " 两种占位符，实际 " + p}
		}
	}
	rest := placeholderPattern.ReplaceAllString(v, "")
	if strings.Contains(rest, "{{") || strings.Contains(rest, "}}") {
		return &ValidationError{Msg: "占位符没写完整（应当是 " + PlaceholderBaseURL + " 这种形式）：" + v}
	}
	return nil
}

func isPathLike(p string) bool {
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/")
}

// SortedKeys 返回要设的键（排序后），供 plan 与界面按稳定顺序展示。
func (a *Agent) SortedKeys() []string {
	keys := make([]string, 0, len(a.Configure.Set))
	for k := range a.Configure.Set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// IsSecret 表示这个值里含网关 key（对外必须打码）。
func IsSecret(v string) bool {
	return strings.Contains(v, PlaceholderKey)
}

// Redacted 把值里的 key 占位符换成 ***。plan 输出、日志、界面一律用它。
//
// 只打码 key，不打码 baseUrl：地址是用户要知道的，key 一旦进了终端回滚或日志就等于泄露。
func Redacted(v string) string {
	return strings.ReplaceAll(v, PlaceholderKey, RedactedValue)
}

// ID 列表（排序后），供测试与列举使用。
func (s *Set) IDs() []string {
	ids := make([]string, 0, len(s.Agents))
	for _, a := range s.Agents {
		ids = append(ids, a.ID)
	}
	return ids
}

// PlanStep 是 plan 输出里的一条「配置」：写哪个文件、按哪种方式合并、改哪些键。
//
// 它**不是安装步**：agent 由用户自己的渠道装（npm / uv / 官方脚本），装配只负责接线。
type PlanStep struct {
	Order  int       `json:"order"`
	ID     string    `json:"id"`
	Title  string    `json:"title"`
	Path   string    `json:"path"`
	Format string    `json:"format"`
	Keys   []PlanKey `json:"keys"`
	Notes  string    `json:"notes,omitempty"`
}

// PlanKey 是一个要设的键。Value 已经打码（含 key 的只显示 ***）。
type PlanKey struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// PlanSteps 把 agent 配方压成 plan 里的「配置」区块，顺序按 id 稳定排列。
//
// 这里**不读 magpie**：plan 是纯数据计算结果，不碰系统，也就没有任何真实 key 出现。
func (s *Set) PlanSteps() []PlanStep {
	out := make([]PlanStep, 0, len(s.Agents))
	for i, a := range s.Agents {
		keys := make([]PlanKey, 0, len(a.Configure.Set))
		for _, k := range a.SortedKeys() {
			keys = append(keys, PlanKey{Key: k, Value: Redacted(a.Configure.Set[k])})
		}
		out = append(out, PlanStep{
			Order:  i + 1,
			ID:     a.ID,
			Title:  a.Title,
			Path:   a.Configure.Path,
			Format: a.Configure.Format,
			Keys:   keys,
			Notes:  a.Notes,
		})
	}
	return out
}
