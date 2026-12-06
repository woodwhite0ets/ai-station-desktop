// Package stack 读「装配配方」并算出装配计划。
//
// 这一版只做两件事：把配方档位渲染成逐步计划（plan），以及如实探测每个组件的
// 安装状态（status）。**不执行任何安装动作** —— 执行面属于下一个里程碑，
// 由受控执行器逐条走白名单 installer，不接受任何 shell 字符串。
//
// 配方是数据，不是脚本：installer 是枚举（package / release-binary /
// docker-image / uv-tool / npm-global / paths / manual），参数是结构化的，
// 没有任何 shell 字符串。用户可以在自己的目录放配方来「搭配其他项目」，
// daemon 只校验与渲染，不因为读到新文件就获得新能力。
package stack

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

//go:embed assets/recipes/*.json assets/recipes/stacks/*.json
var builtin embed.FS

// SchemaVersion 是配方文件格式版本。不认识的版本直接拒绝，不猜。
// HTTP 响应里的 generator.schemaVersion 也报这一份（契约 §13），前端据此判断能不能读。
const SchemaVersion = 1

// 合法的组件形态。
const (
	KindSystem = "system"
	KindUser   = "user"
	KindDocker = "docker"
	KindBinary = "binary"
)

// 合法的安装器枚举。新增一种就等于新增一段要审的代码，所以这张表要短。
const (
	InstallerPackage       = "package"
	InstallerReleaseBinary = "release-binary"
	InstallerDockerImage   = "docker-image"
	InstallerUVTool        = "uv-tool"
	InstallerNpmGlobal     = "npm-global"
	InstallerPaths         = "paths"
	InstallerManual        = "manual"
)

// installerNames 是报错里给人看的那句话的唯一来源（校验与文档口径一致）。
const installerNames = "package / release-binary / docker-image / uv-tool / npm-global / paths / manual"

// Recipe 是一个组件的装配配方。
type Recipe struct {
	SchemaVersion int      `json:"schemaVersion"`
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Kind          string   `json:"kind"`
	Desc          string   `json:"desc"`
	RequiresRoot  bool     `json:"requiresRoot"`
	SizeMB        int      `json:"sizeMB"`
	Ports         []int    `json:"ports"`
	DependsOn     []string `json:"dependsOn"`
	Detect        Detect   `json:"detect"`
	Install       []Step   `json:"install"`
	Verify        []Check  `json:"verify"`
	Notes         string   `json:"notes"`
	Uninstall     *Step    `json:"uninstall"`

	// Builtin 标记配方来自哪里：true = 随二进制分发的内置配方，false = 用户目录里的。
	//
	// 这两个字段不参与 JSON 解码，是加载时打上的来源戳（契约 §4.1）：
	// **执行能力的边界由「配方来自哪里」决定** —— 内置配方是分发内容，等价于代码，
	// 可以带 verify.kind=command；用户配方只能是数据，带 command 一律拒绝。
	Builtin bool   `json:"-"`
	File    string `json:"-"` // 出错时用来指认是哪份文件
}

// Detect 说清「怎么判断它已经在本机上了」。四条依据可以任意组合，至少给一条。
type Detect struct {
	Binary string `json:"binary"`
	// Binaries 是 binary 之外的候选可执行文件（含绝对路径）：任一找到即算在位。
	// 用于「官方客户端装在 /opt 下、PATH 上也可能有符号链接」这类上游不统一的组件。
	Binaries    []string `json:"binaries"`
	VersionArgs []string `json:"versionArgs"`
	Unit        string   `json:"unit"`
	UnitScope   string   `json:"unitScope"` // system（默认）| user
	Container   string   `json:"container"`
	Port        int      `json:"port"`
}

// Step 是一条安装（或卸载）动作。字段按 installer 种类取用，不做自由文本。
type Step struct {
	Installer string `json:"installer"`

	// package
	Apt    string `json:"apt"`
	Dnf    string `json:"dnf"`
	Pacman string `json:"pacman"`

	// release-binary
	Repo        string            `json:"repo"`
	Asset       string            `json:"asset"`
	ArchMap     map[string]string `json:"archMap"`
	SHA256Asset string            `json:"sha256Asset"`
	Format      string            `json:"format"`
	ExtractTo   string            `json:"extractTo"`
	Link        string            `json:"link"`

	// docker-image
	Image     string   `json:"image"`
	Container string   `json:"container"`
	Ports     []string `json:"ports"`
	Volumes   []string `json:"volumes"`
	Restart   string   `json:"restart"`

	// uv-tool / npm-global：包名，安装与卸载都用它
	Package string `json:"package"`

	// paths
	Paths []string `json:"paths"`

	// manual / 通用说明
	Doc   string `json:"doc"`
	Why   string `json:"why"`
	Notes string `json:"notes"`
}

// Check 是验收判据。装配完成的定义是「验收过了」，不是「命令返回 0」。
type Check struct {
	Kind         string   `json:"kind"` // tcp | http | command
	Port         int      `json:"port"`
	URL          string   `json:"url"`
	ExpectStatus int      `json:"expectStatus"`
	BodyContains string   `json:"bodyContains"`
	Argv         []string `json:"argv"`
	ExpectExit   int      `json:"expectExit"`
}

// Component 是档位里的一行：组件 + 角色（必须装 / 建议装 / 可选）。
type Component struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

// Stack 是一个档位的组件清单。顺序即偏好顺序，依赖关系由 dependsOn 决定。
type Stack struct {
	SchemaVersion int         `json:"schemaVersion"`
	ID            string      `json:"id"`
	Title         string      `json:"title"`
	Desc          string      `json:"desc"`
	Components    []Component `json:"components"`
}

// Set 是一次加载的结果：可以同时包含内置配方与用户目录里的配方。
type Set struct {
	Recipes map[string]*Recipe
	Stacks  map[string]*Stack
	Sources []string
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

// RecipesDirError 表示 --recipes 指的目录不可用（不存在或不是目录）。
// 单独成类型，HTTP 层才能把它和「配方内容不合规」一样明确地回 400，而不是 500。
type RecipesDirError struct {
	Dir string
}

func (e *RecipesDirError) Error() string {
	return "配方目录不可用：" + e.Dir
}

var (
	idPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	portMapRegex = regexp.MustCompile(`^\d{1,5}:\d{1,5}$`)
	// packagePattern 是 uv-tool / npm-global 包名的白名单：首字符字母或数字，
	// 其余只允许字母、数字与 . _ @ / -；允许一个前导 @（npm 的 @scope/name）。
	// 空格、引号、; | & $ ` 之类一律不过。
	packagePattern = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9._@/-]*$`)
)

const maxPackageLen = 128

// Load 先读内置配方，再按顺序读用户目录（同 id 覆盖内置），最后统一校验。
// 用户目录不存在不算错误——「没装额外的配方」是常态。
func Load(userDirs ...string) (*Set, error) {
	set := &Set{Recipes: map[string]*Recipe{}, Stacks: map[string]*Stack{}}
	if err := set.loadFS(builtin, "assets/recipes", "内置"); err != nil {
		return nil, err
	}
	for _, dir := range userDirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return nil, &RecipesDirError{Dir: dir}
		}
		if err := set.loadDir(dir); err != nil {
			return nil, err
		}
	}
	if err := set.validate(); err != nil {
		return nil, err
	}
	return set, nil
}

func (s *Set) loadFS(fsys fs.FS, dir, label string) error {
	return fs.WalkDir(fsys, dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return err
		}
		b, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		name := filepath.Base(path)
		isStack := strings.Contains(filepath.ToSlash(path), "/stacks/")
		if err := s.addBytes(label+":"+name, b, isStack, true); err != nil {
			return err
		}
		return nil
	})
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
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		if err := s.addBytes(filepath.Join(dir, e.Name()), b, false, false); err != nil {
			return err
		}
	}
	// 档位固定放在 <dir>/stacks/ 下，和内置配方同构
	stacksDir := filepath.Join(dir, "stacks")
	sentries, err := os.ReadDir(stacksDir)
	if err != nil {
		return nil // 没有 stacks 目录是正常的：用户只加了组件配方
	}
	for _, se := range sentries {
		if se.IsDir() || !strings.HasSuffix(se.Name(), ".json") {
			continue
		}
		sb, err := os.ReadFile(filepath.Join(stacksDir, se.Name()))
		if err != nil {
			return err
		}
		if err := s.addBytes(filepath.Join(stacksDir, se.Name()), sb, true, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *Set) addBytes(file string, b []byte, isStack bool, builtin bool) error {
	if isStack {
		var st Stack
		if err := json.Unmarshal(b, &st); err != nil {
			return &ValidationError{File: file, Field: "json", Msg: err.Error()}
		}
		if st.SchemaVersion != SchemaVersion {
			return &ValidationError{File: file, Field: "schemaVersion", Msg: fmt.Sprintf("只认 %d，实际 %d", SchemaVersion, st.SchemaVersion)}
		}
		s.Stacks[st.ID] = &st
		return nil
	}
	var r Recipe
	if err := json.Unmarshal(b, &r); err != nil {
		return &ValidationError{File: file, Field: "json", Msg: err.Error()}
	}
	if r.SchemaVersion != SchemaVersion {
		return &ValidationError{File: file, Field: "schemaVersion", Msg: fmt.Sprintf("只认 %d，实际 %d", SchemaVersion, r.SchemaVersion)}
	}
	r.Builtin = builtin
	r.File = file
	s.Recipes[r.ID] = &r
	return nil
}

func (s *Set) validate() error {
	ids := make([]string, 0, len(s.Recipes))
	for id := range s.Recipes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := s.Recipes[id]
		if err := r.validate(); err != nil {
			return err
		}
		// 契约 §4.1：用户配方只能是数据，不能定义 argv——执行能力的边界由来源决定。
		// 命中就整份拒绝并说清是哪一份、第几条判据（不静默降级成「跳过」）。
		if !r.Builtin {
			for i, c := range r.Verify {
				if c.Kind == "command" {
					return &ValidationError{
						File:  r.File,
						Field: fmt.Sprintf("verify[%d].kind", i),
						Msg:   ErrCommandNeedsBuiltin,
					}
				}
			}
		}
	}
	for _, id := range ids {
		for _, dep := range s.Recipes[id].DependsOn {
			if _, ok := s.Recipes[dep]; !ok {
				return &ValidationError{File: id, Field: "dependsOn", Msg: "引用了不存在的组件 " + dep}
			}
		}
	}
	if err := s.checkCycles(); err != nil {
		return err
	}

	stackIDs := make([]string, 0, len(s.Stacks))
	for id := range s.Stacks {
		stackIDs = append(stackIDs, id)
	}
	sort.Strings(stackIDs)
	for _, id := range stackIDs {
		st := s.Stacks[id]
		if !idPattern.MatchString(st.ID) {
			return &ValidationError{File: id, Field: "id", Msg: "只允许小写字母、数字和连字符"}
		}
		if strings.TrimSpace(st.Title) == "" {
			return &ValidationError{File: id, Field: "title", Msg: "不能为空"}
		}
		if len(st.Components) == 0 {
			return &ValidationError{File: id, Field: "components", Msg: "至少要有一个组件"}
		}
		seen := map[string]bool{}
		for _, c := range st.Components {
			if _, ok := s.Recipes[c.ID]; !ok {
				return &ValidationError{File: id, Field: "components", Msg: "引用了不存在的组件 " + c.ID}
			}
			if seen[c.ID] {
				return &ValidationError{File: id, Field: "components", Msg: "组件重复 " + c.ID}
			}
			seen[c.ID] = true
			switch c.Role {
			case "required", "recommended", "optional":
			default:
				return &ValidationError{File: id, Field: "components." + c.ID + ".role", Msg: "只能是 required / recommended / optional"}
			}
		}
	}
	// 「一个档位都没有」不是配方错误，是一个合法的空状态：
	// HTTP 面回 200 + availableStacks: []（契约 §13），界面显示「没有找到任何档位」。
	return nil
}

func (r *Recipe) validate() error {
	file := r.ID
	if !idPattern.MatchString(r.ID) {
		return &ValidationError{File: file, Field: "id", Msg: "只允许小写字母、数字和连字符（1–40 字符）"}
	}
	if strings.TrimSpace(r.Title) == "" {
		return &ValidationError{File: file, Field: "title", Msg: "不能为空"}
	}
	switch r.Kind {
	case KindSystem, KindUser, KindDocker, KindBinary:
	default:
		return &ValidationError{File: file, Field: "kind", Msg: "只能是 system / user / docker / binary"}
	}
	seenPort := map[int]bool{}
	for _, p := range r.Ports {
		if p < 1 || p > 65535 || seenPort[p] {
			return &ValidationError{File: file, Field: "ports", Msg: fmt.Sprintf("端口非法或重复：%d", p)}
		}
		seenPort[p] = true
	}
	for _, dep := range r.DependsOn {
		if dep == r.ID {
			return &ValidationError{File: file, Field: "dependsOn", Msg: "不能依赖自己"}
		}
	}
	if !r.Detect.any() {
		return &ValidationError{File: file, Field: "detect", Msg: "至少给一条判据（binary / binaries / unit / container / port）"}
	}
	if r.Detect.Unit != "" {
		switch r.Detect.UnitScope {
		case "", "system", "user":
		default:
			return &ValidationError{File: file, Field: "detect.unitScope", Msg: "只能是 system 或 user"}
		}
	}
	if len(r.Install) == 0 {
		return &ValidationError{File: file, Field: "install", Msg: "至少要有一条安装步骤（没有无人值守方式时写 manual）"}
	}
	for i := range r.Install {
		if err := r.Install[i].validate(fmt.Sprintf("install[%d]", i), true); err != nil {
			return &ValidationError{File: file, Field: err.Field, Msg: err.Msg}
		}
	}
	if len(r.Verify) == 0 {
		return &ValidationError{File: file, Field: "verify", Msg: "至少要有一条验收判据"}
	}
	for i, c := range r.Verify {
		if err := c.validate(); err != nil {
			return &ValidationError{File: file, Field: fmt.Sprintf("verify[%d]", i), Msg: err.Msg}
		}
	}
	if r.Uninstall != nil {
		if err := r.Uninstall.validate("uninstall", false); err != nil {
			return &ValidationError{File: file, Field: err.Field, Msg: err.Msg}
		}
	}
	return nil
}

func (d Detect) any() bool {
	return d.Binary != "" || len(d.Binaries) > 0 || d.Unit != "" || d.Container != "" || d.Port != 0
}

// Candidates 返回要依次尝试的可执行文件：binary 在前，binaries 补在后面。
func (d Detect) Candidates() []string {
	out := make([]string, 0, 1+len(d.Binaries))
	if d.Binary != "" {
		out = append(out, d.Binary)
	}
	for _, b := range d.Binaries {
		if strings.TrimSpace(b) != "" {
			out = append(out, b)
		}
	}
	return out
}

func (c Check) validate() *ValidationError {
	switch c.Kind {
	case "tcp":
		if c.Port < 1 || c.Port > 65535 {
			return &ValidationError{Field: "kind", Msg: "tcp 判据要带合法端口"}
		}
	case "http":
		if !strings.HasPrefix(c.URL, "http://") && !strings.HasPrefix(c.URL, "https://") {
			return &ValidationError{Field: "kind", Msg: "http 判据的 url 必须以 http:// 或 https:// 开头"}
		}
		if c.ExpectStatus < 100 || c.ExpectStatus > 599 {
			return &ValidationError{Field: "kind", Msg: "http 判据要带合法 expectStatus"}
		}
	case "command":
		// 「用户配方不许 command」由 Set.validate 按来源统一判（verify.go 的
		// ErrCommandNeedsBuiltin），这里只管形状。
		if len(c.Argv) == 0 {
			return &ValidationError{Field: "kind", Msg: "command 判据要带 argv"}
		}
	default:
		return &ValidationError{Field: "kind", Msg: "只能是 tcp / http / command"}
	}
	return nil
}

func (s Step) validate(field string, needImage bool) *ValidationError {
	switch s.Installer {
	case InstallerPackage:
		if s.Apt == "" && s.Dnf == "" && s.Pacman == "" {
			return &ValidationError{Field: field, Msg: "package 至少要给 apt / dnf / pacman 之一的包名"}
		}
	case InstallerReleaseBinary:
		if !repoPattern.MatchString(s.Repo) {
			return &ValidationError{Field: field, Msg: "repo 必须形如 owner/name"}
		}
		if !strings.Contains(s.Asset, "{arch}") {
			return &ValidationError{Field: field, Msg: "asset 必须含 {arch} 占位符，按架构取资产"}
		}
		if s.ArchMap["amd64"] == "" || s.ArchMap["arm64"] == "" {
			return &ValidationError{Field: field, Msg: "archMap 必须覆盖 amd64 与 arm64"}
		}
		switch s.Format {
		case "bin", "tar.gz", "tar.zst", "tar.xz":
		default:
			return &ValidationError{Field: field, Msg: "format 只能是 bin / tar.gz / tar.zst / tar.xz"}
		}
	case InstallerDockerImage:
		if s.Container == "" || (needImage && s.Image == "") {
			return &ValidationError{Field: field, Msg: "docker-image 要带 container（-p 与 inspect 用的名字）；安装时还要 image"}
		}
		for _, p := range s.Ports {
			if !portMapRegex.MatchString(p) {
				return &ValidationError{Field: field, Msg: "docker 端口映射要写成 host:container，实际 " + p}
			}
		}
	case InstallerUVTool, InstallerNpmGlobal:
		if strings.TrimSpace(s.Package) == "" {
			return &ValidationError{Field: field, Msg: s.Installer + " 要给出包名（package）"}
		}
		// 包名会进日志、计划、界面，M6 还要拿它构造 argv：形状必须在加载时卡住，
		// 不接受空白、shell 元字符与超长串（契约 §2.3）。
		if len(s.Package) > maxPackageLen {
			return &ValidationError{Field: field, Msg: fmt.Sprintf("%s 的 package 太长（上限 %d 字符）", s.Installer, maxPackageLen)}
		}
		if !packagePattern.MatchString(s.Package) {
			return &ValidationError{Field: field, Msg: s.Installer + " 的 package 只允许字母、数字与 . _ @ / -（可带一个前导 @；不能有空格或 shell 元字符），实际 " + s.Package}
		}
	case InstallerPaths:
		if len(s.Paths) == 0 {
			return &ValidationError{Field: field, Msg: "paths 要给出要删的路径"}
		}
	case InstallerManual:
		if s.Doc == "" && s.Why == "" {
			return &ValidationError{Field: field, Msg: "manual 要给出处（doc）或原因（why），不能空着"}
		}
	default:
		return &ValidationError{Field: field, Msg: "installer 只能是 " + installerNames}
	}
	return nil
}

func (s *Set) checkCycles() error {
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := map[string]int{}
	var walk func(id string) error
	walk = func(id string) error {
		switch color[id] {
		case gray:
			return &ValidationError{File: id, Field: "dependsOn", Msg: "依赖成环"}
		case black:
			return nil
		}
		color[id] = gray
		for _, dep := range s.Recipes[id].DependsOn {
			if err := walk(dep); err != nil {
				return err
			}
		}
		color[id] = black
		return nil
	}
	ids := make([]string, 0, len(s.Recipes))
	for id := range s.Recipes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := walk(id); err != nil {
			return err
		}
	}
	return nil
}

// StackIDs 返回所有档位 id（排序后），供 CLI 列举。
func (s *Set) StackIDs() []string {
	ids := make([]string, 0, len(s.Stacks))
	for id := range s.Stacks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// DefaultStackID 是产品默认档：orca。
const DefaultStackID = "orca"
