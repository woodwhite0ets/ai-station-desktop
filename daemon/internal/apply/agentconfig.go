package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"ai-station-desktop/daemon/internal/agents"
	"ai-station-desktop/daemon/internal/execute"
	"ai-station-desktop/daemon/internal/fsutil"
	"ai-station-desktop/daemon/internal/stack"
)

// 本文件是契约 §2.6「把 agent 接到网关」的执行面，也是整个装配里最危险的一步：
// 它要改的是**用户自己的配置文件**。所以每一条规则都直接对应契约里的一句话：
//
//  1. 只改 set 点名的键；未点名的键与值一律不动（json 走 encoding/json，其余格式走文本级合并，
//     连注释与缩进都保留——比「解析后重写」更保守）；
//  2. 写前备份 <path>.bak-<UTC>（0600）；已是目标值就不写、不备份；
//  3. 解析失败就停手，指出文件与行，绝不「当空的」覆盖；
//  4. 目标文件不存在则创建（含父目录，0600）；
//  5. 这次要写的值里含 key 时，先把文件权限收紧到 0600（原权限进日志/输出），不含 key 则保持原权限；
//  6. 新键用点号路径表达（env-append 例外：键就是变量名）；
//  7. {{gateway.baseUrl}} / {{gateway.key}} 由下面 resolveGateway 从 magpie 读，
//     **key 绝不进日志、不进进度输出、不进 --dry-run**（一律 ***）。

// gateway 是接线目标：网关地址 + 一个可用的 caller key。
type gateway struct {
	BaseURL string
	Key     string
	Note    string // 说明 key 取自哪一条（不含 secret）
}

// gatewayDefaultBaseURL 是契约 §2.6 规则 7 写死的默认值（magpie 网关端口 3425，web 在 3430）。
const gatewayDefaultBaseURL = "http://127.0.0.1:3425"

// callerKeysPath 是契约写死的 key 来源。
func (r *runner) callerKeysPath() string {
	return filepath.Join(r.home, ".config", "magpie", "caller-keys.json")
}

// resolveGateway 按契约 §2.6 规则 7 取 baseUrl 与 key：
//   - key：~/.config/magpie/caller-keys.json，必须是当前用户所有且 mode 0600（不满足就停手，不读内容）；
//     选取规则：`lan: true` 且 secret 非空的第一条；没有就取第一条 secret 非空的；都没有则报错；
//   - baseUrl：默认 http://127.0.0.1:3425；magpie 的 service.args 里显式出现 --gateway=<host:port> 时以它为准。
func (r *runner) resolveGateway(magpieRecipe *stack.Recipe) (gateway, error) {
	path := r.callerKeysPath()
	info, err := os.Stat(path)
	if err != nil {
		return gateway{}, fmt.Errorf("magpie 的 caller key 读不到（%s）：%v", path, err)
	}
	if !info.Mode().IsRegular() {
		return gateway{}, fmt.Errorf("magpie 的 caller key 不是普通文件（%s）", path)
	}
	// 权限校验：必须是当前用户所有、且组/其他位为 0。不满足就停手——不读内容、不降级。
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return gateway{}, fmt.Errorf("magpie 的 caller key 权限是 %04o，必须是 0600（含 key 的文件不能被同机其它用户读到）：停手，不改任何 agent 配置", perm)
	}
	if uid, ok := fileOwner(info); ok && uid != uint32(os.Geteuid()) {
		return gateway{}, fmt.Errorf("magpie 的 caller key 所有者是 uid %d，不是当前用户 %d：停手", uid, os.Geteuid())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return gateway{}, fmt.Errorf("magpie 的 caller key 读不到（%s）：%v", path, err)
	}
	var entries []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		LAN    bool   `json:"lan"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return gateway{}, fmt.Errorf("%s 不是合法的 JSON 数组：%v", path, err)
	}
	picked := -1
	for i, e := range entries {
		if e.LAN && strings.TrimSpace(e.Secret) != "" {
			picked = i
			break
		}
	}
	if picked < 0 {
		for i, e := range entries {
			if strings.TrimSpace(e.Secret) != "" {
				picked = i
				break
			}
		}
	}
	if picked < 0 {
		return gateway{}, fmt.Errorf("%s 里没有任何可用条目（secret 非空）", path)
	}
	gw := gateway{
		BaseURL: gatewayDefaultBaseURL,
		Key:     entries[picked].Secret,
		Note:    fmt.Sprintf("%s 的第 %d 条（%s）", filepath.Base(path), picked+1, describeKeyEntry(entries[picked].ID, entries[picked].Name)),
	}
	if magpieRecipe != nil && magpieRecipe.Service != nil {
		for _, a := range magpieRecipe.Service.Args {
			if v, ok := strings.CutPrefix(a, "--gateway="); ok && strings.TrimSpace(v) != "" {
				gw.BaseURL = "http://" + strings.TrimSpace(v)
			}
		}
	}
	return gw, nil
}

func describeKeyEntry(id, name string) string {
	switch {
	case id != "" && name != "":
		return id + "/" + name
	case id != "":
		return id
	case name != "":
		return name
	default:
		return "无名字"
	}
}

// agentsPhase 是链路最后一步：把本机已装的 agent 接到网关上。
//
// 只跳过、不判失败的情形（契约 §2.6 规则 7）：magpie 没装 / key 文件不存在 / 没有可用条目
// → 结果里说清「服务装配完成，agent 未接线（原因）」，装配本身不算失败。
func (r *runner) agentsPhase(ctx context.Context) string {
	r.rule("配置（把本机已装的 agent 接到网关）")
	if r.agent == nil || len(r.agent.Agents) == 0 {
		r.printf("没有 agent 配置配方\n")
		return ""
	}

	// magpie 的配方（决定 baseUrl 是否被 --gateway= 覆盖）。
	var magpieRecipe *stack.Recipe
	for _, id := range r.set.RecipeIDs() {
		if id == "magpie" {
			magpieRecipe = r.set.Recipes[id]
		}
	}

	var todo []*agents.Agent
	var notInstalled []string
	for _, a := range r.agent.Agents {
		if bin, ok := r.agentInstalled(a); ok {
			r.printf("  %s：在位（%s）\n", a.ID, bin)
			todo = append(todo, a)
			continue
		}
		notInstalled = append(notInstalled, a.ID)
	}
	if len(todo) == 0 {
		r.res.AgentsSkipped = "本机没有装任何 agent（" + joinOr(notInstalled, "") + " 都没找到）"
		r.printf("  %s\n", r.res.AgentsSkipped)
		return ""
	}
	if len(notInstalled) > 0 {
		r.printf("  跳过未安装的：%s（agent 由你自己的渠道装，装配只负责接线）\n", joinOr(notInstalled, ""))
	}

	// 契约 §2.6 规则 7：magpie 没装 → 只跳过 agent 接线，不判整次装配失败。
	// 判据取「装配前的探测结果 或 这次刚装好的」，否则刚装完的网关会被自己判成不存在。
	if !r.gatewayPresent() {
		r.res.AgentsSkipped = "服务装配完成，agent 未接线：magpie 不在位（网关不存在，接线没有意义）"
		r.printf("  ! %s\n", r.res.AgentsSkipped)
		return ""
	}
	gw, err := r.resolveGateway(magpieRecipe)
	if err != nil {
		r.res.AgentsSkipped = "服务装配完成，agent 未接线：" + err.Error()
		r.printf("  ! %s\n", r.res.AgentsSkipped)
		return ""
	}
	r.rememberSecret(gw.Key)
	r.printf("  网关：%s（key 取自 %s，值一律打码）\n", gw.BaseURL, gw.Note)

	var failed []string
	for _, a := range todo {
		if err := r.wireAgent(ctx, a, gw); err != nil {
			// 错误经 redactError 过一遍：即使某条文案里不小心拼了值，也不会打到终端。
			err = r.redactError(err)
			r.printf("  ✗ %s：%s\n", a.ID, err.Error())
			r.res.AgentsFailed = append(r.res.AgentsFailed, a.ID)
			failed = append(failed, a.ID+"（"+err.Error()+"）")
			continue
		}
		r.res.Agents = append(r.res.Agents, a.ID)
		if !r.opt.DryRun {
			r.recordAgent(a.ID, "done")
		}
	}
	if len(failed) > 0 {
		return "agent 接线失败 " + fmt.Sprintf("%d/%d", len(failed), len(todo)) + "：" + strings.Join(failed, "；")
	}
	return ""
}

// gatewayPresent 报告网关（magpie）在不在：装配前就在位，或者这次刚装好。
func (r *runner) gatewayPresent() bool {
	if st, ok := r.statuses["magpie"]; ok && st.Installed {
		return true
	}
	for _, c := range r.res.Components {
		if c.ID == "magpie" && (c.Status == "已安装" || c.Status == "已在位") {
			return true
		}
	}
	// 配方里没有 magpie（用户自己的档位）：不做这个判断，交给 resolveGateway 去读 key。
	_, inPlan := r.statuses["magpie"]
	return !inPlan
}

// agentInstalled 按配方判据找 agent 的可执行文件（只读查找，不执行）。
func (r *runner) agentInstalled(a *agents.Agent) (string, bool) {
	if a.Detect.Binary != "" {
		if p, err := r.det.LookPath(a.Detect.Binary); err == nil {
			return p, true
		}
	}
	for _, cand := range a.Detect.Binaries {
		p := r.det.Expand(cand)
		if r.det.Stat != nil {
			if err := r.det.Stat(p); err == nil {
				return p, true
			}
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

// wireAgent 处理一份 agent 配方：解析值 → 合并 → 备份 → 写 → 验收。
func (r *runner) wireAgent(ctx context.Context, a *agents.Agent, gw gateway) error {
	path := r.det.Expand(a.Configure.Path)
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "..") {
		return fmt.Errorf("configure.path 不是能安全写入的路径：%s", a.Configure.Path)
	}
	values := make(map[string]string, len(a.Configure.Set))
	secret := false
	for k, v := range a.Configure.Set {
		val := resolveValue(v, gw)
		values[k] = val
		if agents.IsSecret(v) {
			secret = true
		}
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	r.printf("  %s → %s（%s）\n", a.ID, path, a.Configure.Format)
	for _, k := range keys {
		r.printf("     %s = %s\n", k, redactValue(a, k, values[k], gw))
	}

	// 配置文件是软链时（stow / chezmoi 管的 dotfiles），写到它指向的真实文件，
	// **不替换软链本身**——否则用户眼里「配置改了、仓库里没变」，软链还被换成了普通文件。
	writePath, err := resolveWriteTarget(path)
	if err != nil {
		return err
	}
	if writePath != path {
		r.printf("     目标：%s 是符号链接 → 实际写 %s（链接本身保持不动）\n", path, writePath)
	}

	old, exists, err := readFileIfExists(writePath)
	if err != nil {
		return err
	}

	var next []byte
	var changed bool
	switch a.Configure.Format {
	case agents.FormatJSONMerge:
		next, changed, err = mergeJSON(old, values)
	case agents.FormatEnvAppend:
		next, changed, err = mergeEnvAppend(old, values)
	case agents.FormatTOMLMerge:
		next, changed, err = mergeFlatText(old, values, formatTOML)
	case agents.FormatYAMLMerge:
		next, changed, err = mergeFlatText(old, values, formatYAML)
	default:
		return fmt.Errorf("不认识的 format：%s", a.Configure.Format)
	}
	if err != nil {
		// 解析失败就停手：绝不「当空的」覆盖（契约 §2.6 规则 4）。
		return fmt.Errorf("%s：%v（原文未改）", path, err)
	}

	// 目标文件已存在时的权限（契约 §2.6 规则 5）。
	mode := os.FileMode(0o600)
	if exists {
		if fi, statErr := os.Stat(writePath); statErr == nil {
			mode = fi.Mode().Perm()
		}
	}
	// 含 key 的文件必须是 0600。**说了就做**：即使这次不需要写内容，
	// 「已是目标值、但权限还是 0644」正是最容易把明文 key 留在盘上的情形。
	if exists && secret && mode != 0o600 {
		if r.opt.DryRun {
			r.printf("     权限：%04o → 0600（真跑时会 chmod：文件里有网关 key）\n", mode)
		} else {
			if err := os.Chmod(writePath, 0o600); err != nil {
				return fmt.Errorf("权限收紧失败（%s，%04o → 0600）：%w", writePath, mode, err)
			}
			r.printf("     权限：%04o → 0600（已 chmod：文件里有网关 key）\n", mode)
			// 契约 §2.6 规则 5：原权限要记进日志（审计行只记事实，不记文件内容）。
			r.audit(a.ID+"/config", fmt.Sprintf("chmod 0600（原 %04o）%s", mode, writePath), nil, 0, 0)
		}
		mode = 0o600
	}
	if secret && !exists {
		mode = 0o600
	}

	if !changed {
		r.printf("     已是目标值：不写、不备份（幂等）\n")
		if a.Configure.Format == agents.FormatJSONMerge {
			r.printf("     （内容已是目标值；JSON 一旦重写会按库的顺序排键、缩进统一 2 空格）\n")
		}
	} else if r.opt.DryRun {
		backup := writePath + ".bak-" + r.now().UTC().Format("20060102T150405Z")
		action := "将写入"
		if exists {
			action = "将备份到 " + backup + " 再写入"
		}
		r.printf("     %s（新文件权限 %04o）\n", action, mode)
	} else {
		if exists {
			backup := writePath + ".bak-" + r.now().UTC().Format("20060102T150405Z")
			if err := fsutil.WriteAtomically(backup, old, 0o600); err != nil {
				return fmt.Errorf("备份失败（%s）：%w", backup, err)
			}
			r.printf("     已备份：%s（0600）\n", backup)
		}
		if err := os.MkdirAll(filepath.Dir(writePath), 0o700); err != nil {
			return err
		}
		if err := fsutil.WriteAtomically(writePath, next, mode); err != nil {
			return fmt.Errorf("写入失败（%s）：%w", writePath, err)
		}
		r.printf("     已写入（%04o）\n", mode)
		switch a.Configure.Format {
		case agents.FormatTOMLMerge, agents.FormatYAMLMerge:
			r.printf("     注意：%s 是文本级合并，只改动点名的键，其余行（含注释）保持原样\n", a.Configure.Format)
		case agents.FormatJSONMerge:
			// 契约 §2.6 规则 1 要求「输出里告知这一点」：JSON 是整文件重写。
			r.printf("     注意：json-merge 会按库的顺序重排键、缩进统一 2 空格；原文在这一步的备份里\n")
		}
	}

	return r.verifyAgent(ctx, a, path)
}

// verifyAgent 按配方判据验收这份接线（command 或 presence）。
func (r *runner) verifyAgent(ctx context.Context, a *agents.Agent, path string) error {
	if r.opt.DryRun {
		for _, c := range a.Verify {
			if c.Kind == "presence" {
				r.printf("     verify: 将检查文件存在 %s\n", path)
			} else {
				r.printf("     verify: 将跑 %s（期望退出码 %d）\n", strings.Join(c.Argv, " "), c.ExpectExit)
			}
		}
		return nil
	}
	for _, c := range a.Verify {
		switch c.Kind {
		case "presence":
			if _, err := os.Stat(path); err != nil {
				return fmt.Errorf("验收没过：%s 不存在", path)
			}
			r.printf("     verify: ✓ %s 存在\n", path)
		case "command":
			if !a.Builtin {
				// 执行能力的边界由来源决定（契约 §4.1）：用户配方只能定义数据。
				return fmt.Errorf("验收没过：%s", agents.ErrCommandNeedsBuiltin)
			}
			res := execute.Run(ctx, r.opt.Runner, execute.Options{StepTimeout: 60 * time.Second}, c.Argv)
			r.audit(a.ID+"/verify", strings.Join(c.Argv, " "), c.Argv, res.ExitCode, res.Duration)
			if res.ExitCode != c.ExpectExit {
				note, _ := res.Note(execute.Options{StepTimeout: 60 * time.Second})
				if tail := strings.TrimSpace(string(res.Output)); tail != "" {
					note += "（输出：" + firstLineOf(tail) + "）"
				}
				return fmt.Errorf("验收没过：%s %s，期望退出码 %d", strings.Join(c.Argv, " "), note, c.ExpectExit)
			}
			r.printf("     verify: ✓ %s 退出码 %d\n", strings.Join(c.Argv, " "), res.ExitCode)
		default:
			return fmt.Errorf("不认识的验收判据：%s", c.Kind)
		}
	}
	return nil
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// resolveValue 把配方里的值占位符换成真值。
func resolveValue(tmpl string, gw gateway) string {
	out := strings.ReplaceAll(tmpl, agents.PlaceholderBaseURL, gw.BaseURL)
	out = strings.ReplaceAll(out, agents.PlaceholderKey, gw.Key)
	return out
}

// redactValue 是「key 绝不进输出」的唯一出口：含 key 的值一律整体打码。
func redactValue(a *agents.Agent, key, value string, gw gateway) string {
	raw := a.Configure.Set[key]
	if !agents.IsSecret(raw) {
		return value
	}
	// 只打码 key 那一段，其余（地址/后缀）照旧显示，用户才知道接的是什么。
	return strings.ReplaceAll(value, gw.Key, agents.RedactedValue)
}

func readFileIfExists(path string) ([]byte, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("读不到 %s：%w", path, err)
	}
	return b, true, nil
}

// ---------- json-merge ----------

// mergeJSON 严格按 encoding/json 解析：**不接受 // 注释与尾逗号**，遇到就算解析失败（契约 §2.6 规则 1）。
//
// 用 UseNumber 读，避免把 user 的 1e6 / 整数读成 float64 再写回去变成 1000000：
// **未点名的键与值不变**（注意：JSON 是整文件重写，文本层面会按库的顺序重排键、缩进统一 2 空格，
// 原文靠备份保留——别把「值不变」当成「一个字节都不变」）。
func mergeJSON(old []byte, set map[string]string) ([]byte, bool, error) {
	doc := map[string]any{}
	if len(bytes.TrimSpace(old)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(old))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return nil, false, jsonParseError(err, old)
		}
		if dec.More() {
			return nil, false, errors.New("JSON 里有多余内容（解析完第一个对象后还有数据）")
		}
	}
	changed := false
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, path := range keys {
		want := set[path]
		cur, err := setJSONPath(doc, path, want)
		if err != nil {
			return nil, false, err
		}
		if cur != want {
			changed = true
		}
	}
	if !changed {
		return old, false, nil
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, false, err
	}
	return append(out, '\n'), true, nil
}

// setJSONPath 在 doc 里按点号路径设值，返回改之前的值。
func setJSONPath(doc map[string]any, path, want string) (string, error) {
	segs := strings.Split(path, ".")
	cur := doc
	for i, seg := range segs {
		if i == len(segs)-1 {
			old := ""
			if v, ok := cur[seg]; ok {
				old = jsonScalar(v)
			}
			cur[seg] = want
			return old, nil
		}
		next, ok := cur[seg]
		if !ok {
			child := map[string]any{}
			cur[seg] = child
			cur = child
			continue
		}
		child, ok := next.(map[string]any)
		if !ok {
			return "", fmt.Errorf("键 %s 现在是 %s，不是对象：不猜怎么合并（原文未改）", strings.Join(segs[:i+1], "."), jsonKind(next))
		}
		cur = child
	}
	return "", nil
}

func jsonScalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

func jsonKind(v any) string {
	switch v.(type) {
	case string:
		return "字符串"
	case json.Number, float64:
		return "数字"
	case bool:
		return "布尔"
	case nil:
		return "null"
	case []any:
		return "数组"
	case map[string]any:
		return "对象"
	default:
		return "未知类型"
	}
}

// jsonParseError 把解析错误指到行号（契约 §2.6 规则 4：指出文件与行）。
func jsonParseError(err error, body []byte) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		line, col := lineCol(body, se.Offset)
		return fmt.Errorf("不是合法 JSON：%v（第 %d 行第 %d 列）", err, line, col)
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		line, col := lineCol(body, te.Offset)
		return fmt.Errorf("不是合法 JSON：%v（第 %d 行第 %d 列）", err, line, col)
	}
	return fmt.Errorf("不是合法 JSON：%v", err)
}

func lineCol(body []byte, offset int64) (line, col int) {
	if offset < 0 || offset > int64(len(body)) {
		offset = int64(len(body))
	}
	line, col = 1, 1
	for _, b := range body[:offset] {
		if b == '\n' {
			line++
			col = 1
			continue
		}
		col++
	}
	return line, col
}

// ---------- env-append ----------

// env-append 是**文本级追加两行**（KEY=value），不动任何既有行（契约 §2.6 规则 1）。
//
// 同名键已存在且值相同 → 跳过（幂等）；值不同 → 报冲突停手（不静默改用户的环境变量）。
var envLinePattern = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)[ \t]*=(.*)$`)

func mergeEnvAppend(old []byte, set map[string]string) ([]byte, bool, error) {
	type envHit struct {
		value string
		line  int
	}
	existing := map[string]envHit{}
	for i, line := range strings.Split(string(old), "\n") {
		if m := envLinePattern.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			existing[m[1]] = envHit{value: strings.TrimSpace(m[2]), line: i + 1}
		}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// 冲突文案**只报键名与行号，不拼任何值**：配方要的值可能就是网关 key，
	// 用户已有的值往往也是 key。契约 §2.6 规则 7：key 绝不进日志、不进任何输出。
	var conflicts []string
	var add []string
	for _, k := range keys {
		if cur, ok := existing[k]; ok {
			if cur.value == set[k] {
				continue
			}
			conflicts = append(conflicts, fmt.Sprintf("%s（第 %d 行）的值与配方要的不同", k, cur.line))
			continue
		}
		add = append(add, k+"="+set[k])
	}
	if len(conflicts) > 0 {
		return nil, false, fmt.Errorf("与已有环境变量冲突，停手（不改用户已有值，也不打印任何一侧的值）：%s", strings.Join(conflicts, "；"))
	}
	if len(add) == 0 {
		return old, false, nil
	}
	out := string(old)
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	out += strings.Join(add, "\n") + "\n"
	return []byte(out), true, nil
}

// ---------- toml / yaml：文本级合并 ----------

type textFormat int

const (
	formatTOML textFormat = iota
	formatYAML
)

var (
	tomlKeyPattern = regexp.MustCompile(`^([A-Za-z0-9_-]+)[ \t]*=[ \t]*(.*)$`)
	yamlKeyPattern = regexp.MustCompile(`^([A-Za-z0-9_-]+)[ \t]*:[ \t]*(.*)$`)
	tomlTableLine  = regexp.MustCompile(`^[ \t]*\[`)
)

// mergeFlatText 是 toml/yaml 的合并：**保住每一行、只改点名的顶层键**。
//
// 为什么不用「解析后重写」：标准库没有 TOML/YAML，go.mod 又必须零依赖（硬线）；
// 自己写一个完整解析器，风险远大于收益——写坏了是用户配置的数据事故。
// 所以这里只做**能证明安全**的那一档：
//   - 只认列 0 的 `key = value` / `key: value`（顶层标量键）；
//   - 目标键的值是多行/集合/块标量（"""…"""、[a, b]、下面带缩进块）→ 停手，指出行号；
//   - 目标键在文件里出现两次 → 停手（该听谁的说不清）；
//   - 文件看起来根本不是这个格式（没有任何顶层赋值行）→ 停手。
//
// 超出这一档的文件不会被改坏：原文一个字节都不动，错误里说清为什么。
func mergeFlatText(old []byte, set map[string]string, format textFormat) ([]byte, bool, error) {
	text := string(old)
	lines := strings.Split(text, "\n")

	// 先把「配方本身错」的情况挡掉：点号路径在文本级合并里没有正确语义
	// （把一个 a.b 当字面键名写进顶层，读的人会以为是嵌套）。
	// 放在看文件内容之前：配方写错了，跟目标文件长什么样无关。
	for _, key := range sortedKeys(set) {
		if strings.Contains(key, ".") {
			return nil, false, fmt.Errorf("键 %s 是点号路径：%s 的文本级合并只支持单段顶层键（不重写嵌套结构），停手，原文未改", key, map[textFormat]string{formatTOML: "TOML", formatYAML: "YAML"}[format])
		}
	}

	pattern := tomlKeyPattern
	if format == formatYAML {
		pattern = yamlKeyPattern
	}
	name := "TOML"
	if format == formatYAML {
		name = "YAML"
	}

	tableStart := len(lines) // TOML：第一个 [table] 之后就不再是顶层
	found := map[string][]int{}
	anyAssign := false
	for i, line := range lines {
		if format == formatTOML && tomlTableLine.MatchString(line) && tableStart == len(lines) {
			tableStart = i
		}
		if i >= tableStart && format == formatTOML {
			continue
		}
		m := pattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		anyAssign = true
		found[m[1]] = append(found[m[1]], i)
	}
	if len(bytes.TrimSpace(old)) > 0 && !anyAssign {
		return nil, false, fmt.Errorf("看不出是 %s（一行顶层 key %s value 都没有）：停手，原文未改",
			name, map[textFormat]string{formatTOML: "=", formatYAML: ":"}[format])
	}

	changed := false
	var appendKeys []string
	for _, key := range sortedKeys(set) {
		want := set[key]
		idxs := found[key]
		switch len(idxs) {
		case 0:
			appendKeys = append(appendKeys, key)
		case 1:
			i := idxs[0]
			if err := checkScalarLine(lines, i, key, format); err != nil {
				return nil, false, err
			}
			newLine := renderKeyLine(key, want, format)
			if lines[i] != newLine {
				lines[i] = newLine
				changed = true
			}
		default:
			return nil, false, fmt.Errorf("%s 里的键 %s 出现了 %d 次（第 %s 行）：不猜该听谁的，停手",
				name, key, len(idxs), joinInts(idxs))
		}
	}
	if len(appendKeys) > 0 {
		insertAt := len(lines)
		beforeTable := false
		if format == formatTOML && tableStart < len(lines) {
			// TOML：写在 [table] 之后就变成那个表的键了，所以必须插在表头之前。
			insertAt = tableStart
			beforeTable = true
		}
		// 收掉尾部空行，把新键插在最后一条有效行的后面。
		for insertAt > 0 && strings.TrimSpace(lines[insertAt-1]) == "" {
			insertAt--
		}
		var newLines []string
		if insertAt > 0 && format == formatTOML {
			newLines = append(newLines, "") // 与上面内容空一行（纯排版）
		}
		for _, key := range appendKeys {
			newLines = append(newLines, renderKeyLine(key, set[key], format))
		}
		if beforeTable && insertAt == tableStart {
			// 表头前面原本一行空行都没有，补一行；原来就有空行的话让它留着，不重复补。
			newLines = append(newLines, "")
		}
		lines = append(lines[:insertAt:insertAt], append(newLines, lines[insertAt:]...)...)
		changed = true
	}
	if !changed {
		return old, false, nil
	}
	return []byte(strings.Join(lines, "\n")), true, nil
}

// checkScalarLine 确认「这一行是一个能干掉的标量」，否则停手。
func checkScalarLine(lines []string, i int, key string, format textFormat) error {
	line := lines[i]
	var value string
	if format == formatTOML {
		value = tomlKeyPattern.FindStringSubmatch(line)[2]
	} else {
		value = yamlKeyPattern.FindStringSubmatch(line)[2]
	}
	value = strings.TrimSpace(value)
	switch {
	case value == "" && nextLineIndented(lines, i):
		return fmt.Errorf("键 %s（第 %d 行）下面是嵌套内容：最小合并器不重写嵌套结构，停手，原文未改", key, i+1)
	case strings.HasPrefix(value, `"""`), strings.HasPrefix(value, "'''"),
		strings.HasPrefix(value, "["), strings.HasPrefix(value, "{"),
		strings.HasPrefix(value, "|"), strings.HasPrefix(value, ">"):
		return fmt.Errorf("键 %s（第 %d 行）的值是多行或集合：最小合并器不重写它，停手，原文未改", key, i+1)
	}
	return nil
}

func nextLineIndented(lines []string, i int) bool {
	for j := i + 1; j < len(lines); j++ {
		if strings.TrimSpace(lines[j]) == "" {
			continue
		}
		return strings.HasPrefix(lines[j], " ") || strings.HasPrefix(lines[j], "\t")
	}
	return false
}

func renderKeyLine(key, value string, format textFormat) string {
	if format == formatTOML {
		return key + " = " + tomlValue(value)
	}
	return key + ": " + yamlValue(value)
}

// tomlValue：TOML 的字符串必须带引号（裸 URL 不是合法 TOML）。
func tomlValue(v string) string {
	return strconv.Quote(v)
}

// yamlValue：能安全写成 plain scalar 就写 plain（与配方的样例一致），否则加双引号。
func yamlValue(v string) string {
	if v == "" {
		return `""`
	}
	needQuote := strings.Contains(v, ": ") || strings.Contains(v, " #") ||
		strings.HasPrefix(v, " ") || strings.HasSuffix(v, " ") ||
		strings.ContainsAny(v, "\n\"'")
	if strings.ContainsAny(v[:1], "-?:,[]{}#&*!|>%@`") {
		needQuote = true
	}
	if needQuote {
		return strconv.Quote(v)
	}
	return v
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func joinInts(list []int) string {
	parts := make([]string, 0, len(list))
	for _, n := range list {
		parts = append(parts, strconv.Itoa(n+1))
	}
	return strings.Join(parts, "、")
}

// resolveWriteTarget 处理「配置文件是软链」这件事（stow / chezmoi 管的 dotfiles 很常见）。
//
// 返回真正该写的物理路径：
//   - 不是软链 → 原路径；
//   - 是软链 → 顺着读到底（最多 16 层，防环），写到**目标文件**；
//     目标还不存在（悬空链接）时，就写到它将要出现的位置，链接本身保持不动。
//
// 为什么不能直接 rename 到软链路径：`fsutil.WriteAtomically` 是「临时文件 + rename」，
// rename 到软链路径会把**软链本身**换成普通文件，用户仓库里的真文件反而没被改。
func resolveWriteTarget(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		return "", fmt.Errorf("看不到 %s：%w", path, err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	target := path
	for i := 0; i < 16; i++ {
		link, err := os.Readlink(target)
		if err != nil {
			return "", fmt.Errorf("读不了符号链接 %s：%w", target, err)
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(target), link)
		}
		target = filepath.Clean(link)
		next, err := os.Lstat(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return target, nil // 悬空链接：写到它指向的位置
			}
			return "", fmt.Errorf("看不到 %s 指向的 %s：%w", path, target, err)
		}
		if next.Mode()&os.ModeSymlink == 0 {
			return target, nil
		}
	}
	return "", fmt.Errorf("符号链接层数超过 16（%s）：不猜，停手", path)
}
