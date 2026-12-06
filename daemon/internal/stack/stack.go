// Package stack 读「装配配方」并算出装配计划。
//
// 这一版只做两件事：把配方档位渲染成逐步计划（plan），以及如实探测每个组件的
// 安装状态（status）。**不执行任何安装动作** —— 执行面属于下一个里程碑，
// 由受控执行器逐条走白名单 installer，不接受任何 shell 字符串。
//
// 配方是数据，不是脚本：installer 是枚举（package / release-binary /
// docker-image / paths / manual），参数是结构化的。用户可以在自己的目录放
// 配方来「搭配其他项目」，daemon 只校验与渲染，不因为读到新文件就获得新能力。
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

//go:embed assets/recipes/*.json assets/recipes/stacks/*.json assets/templates/*/*
var builtin embed.FS

// ReadTemplate 读内置模板（路径相对 assets/templates，例如 kb/README.md）。
//
// 模板必须 embed 进二进制：否则打包后 M6 在目标机器上「建目录时复制进去」没有来源
// （源码树不在那儿）。配方的 templates 字段指向这里的路径。
func ReadTemplate(name string) ([]byte, error) {
	return builtin.ReadFile("assets/templates/" + name)
}

// TemplateNames 列出内置模板名（排序后），供列举与测试。
func TemplateNames() []string {
	entries, err := builtin.ReadDir("assets/templates")
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		files, err := builtin.ReadDir("assets/templates/" + e.Name())
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			out = append(out, e.Name()+"/"+f.Name())
		}
	}
	sort.Strings(out)
	return out
}

// SchemaVersion 是配方文件格式版本。不认识的版本直接拒绝，不猜。
// HTTP 响应里的 generator.schemaVersion 也报这一份（契约 §13），前端据此判断能不能读。
const SchemaVersion = 1

// 合法的组件形态。
const (
	KindSystem = "system"
	KindUser   = "user"
	KindDocker = "docker"
	KindBinary = "binary"
	// KindPaths 是「只是一组目录」的组件（markdown 知识库）：不装包、不起服务，
	// 装配动作就是建目录。它的判据只能是目录本身（detect.dir / verify.kind=path）。
	KindPaths = "paths"
)

// 合法的安装器枚举。新增一种就等于新增一段要审的代码，所以这张表要短。
const (
	InstallerPackage       = "package"
	InstallerReleaseBinary = "release-binary"
	InstallerDockerImage   = "docker-image"
	InstallerPaths         = "paths"
	InstallerManual        = "manual"
	// InstallerTemplates 只用于卸载：删掉「我们放进去的模板文件」，目录本身永不删。
	// 它和 paths 分开是故意的——paths 的语义是「删这些路径」，
	// 而 kind=paths 的组件（知识库）里放的是用户数据，不允许有那条路径。
	InstallerTemplates = "templates"
)

// Template 是一份「装配时放进目录」的模板文件（知识库的索引 README 就是这一类）。
//
// From 是内置模板名（assets/templates 下，例如 kb/README.md）；To 是目标目录里的文件名。
// 它存在的理由：模板要能被打包进二进制，而不是只在源码树里躺着。
type Template struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Recipe 是一个组件的装配配方。
type Recipe struct {
	SchemaVersion int          `json:"schemaVersion"`
	ID            string       `json:"id"`
	Title         string       `json:"title"`
	Kind          string       `json:"kind"`
	Desc          string       `json:"desc"`
	RequiresRoot  bool         `json:"requiresRoot"`
	SizeMB        int          `json:"sizeMB"`
	Ports         []int        `json:"ports"`
	DependsOn     []string     `json:"dependsOn"`
	Detect        Detect       `json:"detect"`
	Install       []Step       `json:"install"`
	Templates     []Template   `json:"templates"`
	Service       *ServiceSpec `json:"service"`
	Verify        []Check      `json:"verify"`
	Notes         string       `json:"notes"`
	Uninstall     *Step        `json:"uninstall"`

	// Builtin 标记配方来自哪里：true = 随二进制分发的内置配方，false = 用户目录里的。
	//
	// 这两个字段不参与 JSON 解码，是加载时打上的来源戳（契约 §4.1）：
	// **执行能力的边界由「配方来自哪里」决定** —— 内置配方是分发内容，等价于代码，
	// 可以带 verify.kind=command；用户配方只能是数据，带 command 一律拒绝。
	Builtin bool   `json:"-"`
	File    string `json:"-"` // 出错时用来指认是哪份文件
}

// Detect 说清「怎么判断它已经在本机上了」。几条依据可以任意组合，至少给一条。
type Detect struct {
	Binary string `json:"binary"`
	// Binaries 是 binary 之外的候选可执行文件（绝对路径或 ~/ 开头）：任一找到即算在位。
	// 用于「上游把可执行文件装在 /opt 或 ~/.local/opt 下、PATH 上也可能有符号链接」这类
	// 不统一的安装方式（Orca 就是：桌面客户端自带一份，server tarball 装另一份）。
	Binaries    []string `json:"binaries"`
	VersionArgs []string `json:"versionArgs"`
	Unit        string   `json:"unit"`
	UnitScope   string   `json:"unitScope"` // system（默认）| user
	Container   string   `json:"container"`
	Port        int      `json:"port"`

	// 目录形态的组件（markdown 知识库就是这一类）：目录存在，且里面有足够的文件。
	// 不装服务、不占端口，判据只能是「那个目录还在不在、里面有没有内容」。
	Dir         string `json:"dir"`         // 绝对路径或 ~ 开头
	DirSuffix   string `json:"dirSuffix"`   // 只数这个后缀的文件（例如 .md）
	DirMinFiles int    `json:"dirMinFiles"` // 至少这么多个匹配文件（未填按 1 算）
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

	// paths
	Paths []string `json:"paths"`
	// Files 只用于卸载（installer=templates）：装配时我们放进那个目录的文件（相对文件名）。
	// 它们是「自己装的东西」，但删之前仍要逐字节比对模板（见契约 §2.7）。
	Files []string `json:"files"`

	// manual / 通用说明
	Doc   string `json:"doc"`
	Why   string `json:"why"`
	Notes string `json:"notes"`
}

// Check 是验收判据。装配完成的定义是「验收过了」，不是「命令返回 0」。
type Check struct {
	Kind         string   `json:"kind"` // tcp | http | command | path
	Port         int      `json:"port"`
	URL          string   `json:"url"`
	ExpectStatus int      `json:"expectStatus"`
	BodyContains string   `json:"bodyContains"`
	Argv         []string `json:"argv"`
	ExpectExit   int      `json:"expectExit"`
	Path         string   `json:"path"` // kind=path：目录存在且可读（绝对路径或 ~ 开头）
}

// service.manager 的枚举。
const (
	ServiceSystemdUser   = "systemd-user"
	ServiceSystemdSystem = "systemd-system"
	ServiceNone          = "none"
)

// ServicePathPlaceholder 是 service.env.PATH 的占位值：M6 装配时替换成当时的 PATH。
//
// 为什么必须显式写 PATH：user unit 不继承登录 shell 的环境，配方里的 exec 又是绝对路径，
// 但 exec 自己再去调 `git` / `node` 时全靠 PATH。本机 magpie 的 unit 就是踩过这个坑才补的。
const ServicePathPlaceholder = "<启动时的 PATH>"

// ServiceLANAddressPlaceholder 是 args 里唯一允许的占位符：本机局域网地址。
//
// 为什么需要它：orca 的 LAN 配对要 `--pairing-address <局域网地址>`，而这个地址不能写进
// 仓库（配方会进 git）。M6 装配时把它替换成本机局域网地址；取不到时用 127.0.0.1 并在
// 输出里明说「只本机能配对」。args 禁 shell 元字符，所以占位符用 @…@ 这种不会撞车的写法。
const ServiceLANAddressPlaceholder = "@LAN_ADDRESS@"

// ServiceSpec 说清「装完之后怎么常驻」。
//
// 没有这一块，装配只到「装包」：二进制在磁盘上，但没在跑、开机也不起。
type ServiceSpec struct {
	Manager string            `json:"manager"` // systemd-user | systemd-system | none
	Unit    string            `json:"unit"`    // unit 名，可带或不带 .service
	Exec    string            `json:"exec"`    // 必须绝对路径或 ~ 开头（不许裸命令名）
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	// Enable 的语义：true = 写 unit 并 `enable --now`（开机自起）；
	// false = 只写 unit + daemon-reload，不 enable、不启动（用户自己决定什么时候起）。
	Enable bool `json:"enable"`
}

// UnitName 是 M6 实际要在 systemd 里写的 unit 名：没带 .service 就补上。
// 配方允许两种写法，规范化只在这里做一次，别让 M6 各写一份。
func (svc *ServiceSpec) UnitName() string {
	if svc == nil || svc.Unit == "" {
		return ""
	}
	if strings.HasSuffix(svc.Unit, ".service") {
		return svc.Unit
	}
	return svc.Unit + ".service"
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
	idPattern           = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	repoPattern         = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	portMapRegex        = regexp.MustCompile(`^\d{1,5}:\d{1,5}$`)
	unitPattern         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,63}$`)
	envKeyRegex         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	argPlaceholderRegex = regexp.MustCompile(`@[A-Z_]+@`)
)

// forbiddenArgChars 是 args 里不允许出现的字符。
//
// args 本来就是分开的 argv（M6 不用 shell），所以空格、引号、`;` `|` `$` 这类在这里
// 没有任何正当用途——出现就说明写配方的人脑子里还是 shell 字符串，直接在加载阶段拒掉。
const forbiddenArgChars = " \t\n\r;&|$`<>(){}\\\n\"'*?!"

// requiresService 是「光装不跑等于没装」的组件：契约要求它们必须写 service 块。
//
// 只点名 orca 与 magpie：它们是链路的两个端点（工作台、模型网关），装了不跑，
// 用户看到的依旧是「装完什么也没发生」。知识库默认零服务，不在点名之列。
var requiresService = map[string]bool{"orca": true, "magpie": true}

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
	case KindSystem, KindUser, KindDocker, KindBinary, KindPaths:
	default:
		return &ValidationError{File: file, Field: "kind", Msg: "只能是 system / user / docker / binary / paths"}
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
		return &ValidationError{File: file, Field: "detect", Msg: "至少给一条判据（binary / unit / container / port）"}
	}
	for i, b := range r.Detect.Binaries {
		if !isAbsOrHomePath(b) {
			return &ValidationError{File: file, Field: fmt.Sprintf("detect.binaries[%d]", i), Msg: "必须是绝对路径或以 ~/ 开头，且不许出现 ..：" + b}
		}
	}
	if r.Detect.Dir != "" && !isAbsOrHomePath(r.Detect.Dir) {
		return &ValidationError{File: file, Field: "detect.dir", Msg: "必须是绝对路径或以 ~/ 开头，且不许出现 ..：" + r.Detect.Dir}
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
	for i, t := range r.Templates {
		if err := t.validate(fmt.Sprintf("templates[%d]", i)); err != nil {
			return &ValidationError{File: file, Field: err.Field, Msg: err.Msg}
		}
	}
	if len(r.Templates) > 0 && r.Kind != KindPaths {
		return &ValidationError{File: file, Field: "templates", Msg: "v1 只允许 kind=paths 的组件带模板（目录形态才有「放进目录」这件事）"}
	}
	if r.Uninstall != nil {
		if err := r.Uninstall.validate("uninstall", false); err != nil {
			return &ValidationError{File: file, Field: err.Field, Msg: err.Msg}
		}
	}
	// 契约 §2.7 的通则：kind=paths 的组件，卸载**永不删除用户数据**。
	// 结构上就不给它删目录的能力：卸载只能用 templates（只删我们放进去的文件），
	// 不许用 paths（那会被理解为「删这个目录」）。
	if r.Kind == KindPaths && r.Uninstall != nil && r.Uninstall.Installer != InstallerTemplates {
		return &ValidationError{File: file, Field: "uninstall.installer", Msg: "kind=paths 的组件卸载只能用 templates installer（只删我们放进去的文件，目录永不删）"}
	}
	if r.Kind != KindPaths && r.Uninstall != nil && r.Uninstall.Installer == InstallerTemplates {
		return &ValidationError{File: file, Field: "uninstall.installer", Msg: "templates 卸载只用于 kind=paths 的组件"}
	}
	if r.Service != nil {
		if err := r.Service.validate("service"); err != nil {
			return &ValidationError{File: file, Field: err.Field, Msg: err.Msg}
		}
	}
	if requiresService[r.ID] && r.Service == nil {
		return &ValidationError{File: file, Field: "service", Msg: "这个组件必须写 service 块（装完要真在跑，怎么跑是契约的一部分）"}
	}
	return nil
}

func (t Template) validate(field string) *ValidationError {
	if t.From == "" {
		return &ValidationError{Field: field + ".from", Msg: "要给内置模板名（例如 kb/README.md）"}
	}
	if _, err := ReadTemplate(t.From); err != nil {
		return &ValidationError{Field: field + ".from", Msg: "内置模板里没有这份文件：" + t.From}
	}
	if err := checkPlainFileName(t.To); err != nil {
		return &ValidationError{Field: field + ".to", Msg: err.Msg}
	}
	return nil
}

// checkPlainFileName 只放行「一个文件名」：不许目录分隔符、不许 .. ——
// 模板只能落在组件自己的目录里，不能顺着相对路径跑到别处。
func checkPlainFileName(name string) *ValidationError {
	if name == "" || name == "." || name == ".." {
		return &ValidationError{Msg: "文件名不能为空、. 或 ..：" + name}
	}
	if strings.ContainsAny(name, "/\\") {
		return &ValidationError{Msg: "只能是文件名，不能带目录：" + name}
	}
	return nil
}

func (svc *ServiceSpec) validate(field string) *ValidationError {
	switch svc.Manager {
	case ServiceSystemdUser, ServiceSystemdSystem, ServiceNone:
	default:
		return &ValidationError{Field: field + ".manager", Msg: "只能是 systemd-user / systemd-system / none"}
	}
	if svc.Manager == ServiceNone {
		// none = 不靠服务管理器常驻（容器自带 restart 策略、或者就是个目录）。
		return nil
	}
	if !unitPattern.MatchString(svc.Unit) {
		return &ValidationError{Field: field + ".unit", Msg: "只能是字母、数字与 @ . _ -（不带路径、不带空格）：" + svc.Unit}
	}
	if !isAbsOrHomePath(svc.Exec) {
		return &ValidationError{Field: field + ".exec", Msg: "必须是绝对路径或以 ~/ 开头，不许写裸命令名（user unit 的 PATH 不可靠）：" + svc.Exec}
	}
	for i, a := range svc.Args {
		if strings.ContainsAny(a, forbiddenArgChars) {
			return &ValidationError{Field: fmt.Sprintf("%s.args[%d]", field, i), Msg: "不允许 shell 元字符或空白（args 是分开的 argv，不经 shell）：" + a}
		}
		// args 里唯一允许的占位符是「本机局域网地址」；别的 @…@ 一律拒。
		for _, ph := range argPlaceholderRegex.FindAllString(a, -1) {
			if ph != ServiceLANAddressPlaceholder {
				return &ValidationError{Field: fmt.Sprintf("%s.args[%d]", field, i), Msg: "args 里只允许 " + ServiceLANAddressPlaceholder + " 一种占位符，实际 " + ph}
			}
		}
		// 占位符没闭合（只有前半个 @）也当错：那会被原样写进 unit。
		if rest := argPlaceholderRegex.ReplaceAllString(a, ""); strings.Count(rest, "@")%2 != 0 {
			return &ValidationError{Field: fmt.Sprintf("%s.args[%d]", field, i), Msg: "占位符没写完整（应当是 " + ServiceLANAddressPlaceholder + " 这种形式）：" + a}
		}
	}
	for k := range svc.Env {
		if !envKeyRegex.MatchString(k) {
			return &ValidationError{Field: field + ".env", Msg: "环境变量名不合法：" + k}
		}
	}
	if strings.TrimSpace(svc.Env["PATH"]) == "" {
		return &ValidationError{Field: field + ".env.PATH", Msg: "必须显式写 PATH（user unit 不继承登录 shell 的 PATH；装配时填 " + ServicePathPlaceholder + "）"}
	}
	return nil
}

func (d Detect) any() bool {
	return d.Binary != "" || len(d.Binaries) > 0 || d.Unit != "" || d.Container != "" || d.Port != 0 || d.Dir != ""
}

// Candidates 返回要依次尝试的可执行文件：binary 在前，binaries 补在后面。
// 顺序有意义：PATH 上的名字最可能是用户当前真正在用的那份。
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
		if len(c.Argv) == 0 {
			return &ValidationError{Field: "kind", Msg: "command 判据要带 argv"}
		}
	case "path":
		if !isAbsOrHomePath(c.Path) {
			return &ValidationError{Field: "kind", Msg: "path 判据要给绝对路径或 ~/ 开头的目录：" + c.Path}
		}
	default:
		return &ValidationError{Field: "kind", Msg: "只能是 tcp / http / command / path"}
	}
	return nil
}

// IsAbsOrHomePath 是「这个路径能直接交给执行器」的唯一判据（导出给装配用同一份规则）。
func IsAbsOrHomePath(p string) bool { return isAbsOrHomePath(p) }

// isAbsOrHomePath 是「这个路径能直接交给执行器」的唯一判据：绝对路径或 ~ 开头，
// 且**不许出现 `..` 段**（`~/../../etc/passwd` 这种能绕过「只在自己家目录里写」的假设）。
// 裸名字一律不算——那会让执行结果取决于谁在什么环境里跑。
func isAbsOrHomePath(p string) bool {
	if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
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
	case InstallerPaths:
		if len(s.Paths) == 0 {
			return &ValidationError{Field: field, Msg: "paths 要给出要建/删的路径"}
		}
	case InstallerTemplates:
		// 只用于卸载：template 组件（知识库）里，我们放进去的只有这些文件。
		if needImage {
			return &ValidationError{Field: field, Msg: "templates 只能用于卸载，不能当安装器"}
		}
		if len(s.Files) == 0 {
			return &ValidationError{Field: field + ".files", Msg: "templates 卸载要列出我们放进去的文件（例如 README.md）"}
		}
		if len(s.Paths) == 0 {
			return &ValidationError{Field: field, Msg: "templates 卸载要给出目标目录（用来定位与提示保留了哪里的笔记）"}
		}
		for _, f := range s.Files {
			if err := checkPlainFileName(f); err != nil {
				return &ValidationError{Field: field + ".files", Msg: err.Msg}
			}
		}
		for _, p := range s.Paths {
			if !isAbsOrHomePath(p) {
				return &ValidationError{Field: field + ".paths", Msg: "必须是绝对路径或以 ~/ 开头，且不许出现 ..：" + p}
			}
		}
	case InstallerManual:
		if s.Doc == "" && s.Why == "" {
			return &ValidationError{Field: field, Msg: "manual 要给出处（doc）或原因（why），不能空着"}
		}
	default:
		return &ValidationError{Field: field, Msg: "installer 只能是 package / release-binary / docker-image / paths / manual"}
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

// RecipeIDs 返回这次加载到的组件 id（排序后），供列举与测试用。
func (s *Set) RecipeIDs() []string {
	ids := make([]string, 0, len(s.Recipes))
	for id := range s.Recipes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// DefaultStackID 是产品默认档：orca。
const DefaultStackID = "orca"
