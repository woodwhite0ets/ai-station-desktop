package actions

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"ai-station-desktop/daemon/internal/fsutil"
)

// 本文件是「daemon 自己改本机文件」的那三个动作：写 token、改监听地址、装 systemd 单元。
//
// 它们不产生任何子进程，argv 恒为空切片——契约里这就是「这一步不是命令」的标记。
// 写盘一律走 internal/fsutil（同目录临时文件 → fsync → rename），保留其它字段。

// configMode 是 config.json 的强制权限：里面要放 token，写的那一刻就降到 0600，
// 不沿用旧文件权限位（旧文件是 0644 时，新 token 会被同机其它用户读到）。
const configMode os.FileMode = 0o600

// unitMode 是新建 systemd 单元文件的权限（systemd 只要求可读）。
const unitMode os.FileMode = 0o644

// applyToken 生成 32 字节随机数并以十六进制写进 config.json 的 token 字段。
//
// token 明文只进本次响应的 secret 字段（契约 §11「只显示一次」）：
// steps[].output、审计日志、verify、后续接口都不出现它。
func applyToken(env Env) (Applied, error) {
	path := env.configPath()
	fields, _, err := readConfigFields(env, path)
	if err != nil {
		return Applied{}, err
	}
	buf := make([]byte, 32)
	if _, err := io.ReadFull(env.Rand, buf); err != nil {
		return Applied{}, fmt.Errorf("读取随机源失败: %w", err)
	}
	token := hex.EncodeToString(buf)
	raw, err := json.Marshal(token)
	if err != nil {
		return Applied{}, err
	}
	fields["token"] = raw
	data, err := encodeConfig(fields)
	if err != nil {
		return Applied{}, err
	}
	if err := fsutil.WriteAtomically(path, data, configMode); err != nil {
		return Applied{}, fmt.Errorf("写 %s 失败: %w", path, err)
	}
	return Applied{
		Output: "已写入 " + path + "：token 是 32 字节随机数的十六进制（64 位），文件权限强制为 " +
			octal(configMode) + "（不沿用旧权限位）。明文只在本次响应的 secret 字段里出现一次，" +
			"之后只能从这个文件读取。重启 daemon 后鉴权才生效。",
		Secret: token,
	}, nil
}

// applyListen 把 addr 改回回环地址，保留原来的端口与文件权限位。
func applyListen(env Env) (Applied, error) {
	path := env.configPath()
	fields, mode, err := readConfigFields(env, path)
	if err != nil {
		return Applied{}, err
	}
	next := "127.0.0.1:" + addrPort(env.Cfg.Addr)
	raw, err := json.Marshal(next)
	if err != nil {
		return Applied{}, err
	}
	fields["addr"] = raw
	data, err := encodeConfig(fields)
	if err != nil {
		return Applied{}, err
	}
	if err := fsutil.WriteAtomically(path, data, mode); err != nil {
		return Applied{}, fmt.Errorf("写 %s 失败: %w", path, err)
	}
	return Applied{Output: "已写入 " + path + "：addr = " + next + "（权限 " + octal(mode) + "）。" +
		"重启 daemon 后只在本机监听；如果你现在是通过局域网 IP 或远程设备连进来的，重启后会连不上，请回到本机操作。"}, nil
}

// readConfigFields 读现有 config.json 的全部字段（保留其它字段用）与权限位。
// 文件不存在是正常情况（第一次写）：返回空字段 + 0600。
func readConfigFields(env Env, path string) (map[string]json.RawMessage, os.FileMode, error) {
	fields := map[string]json.RawMessage{}
	mode := configMode
	data, err := env.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &fields); err != nil {
			return nil, 0, fmt.Errorf("%s 不是合法 JSON，一个字节都没改: %w", path, err)
		}
		if fi, statErr := env.Stat(path); statErr == nil {
			mode = fi.Mode().Perm()
		}
	case errors.Is(err, fs.ErrNotExist):
		// 新建文件用 0600
	default:
		return nil, 0, fmt.Errorf("读 %s 失败: %w", path, err)
	}
	return fields, mode, nil
}

func encodeConfig(fields map[string]json.RawMessage) ([]byte, error) {
	b, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化配置失败: %w", err)
	}
	return append(b, '\n'), nil
}

// ---------- enable.autostart ----------

// unitSpec 是「要写成什么样」的结果：内容 + 填进去的那几个值（给输出用）。
type unitSpec struct {
	content []byte
	user    string
	group   string
	exec    string
}

// unitFieldOK 限制允许进单元文件的字符：name/group/home/uid/可执行路径都不该含
// 空白、换行或 = ，否则被手改过的 /etc/passwd 能往 root 拥有的单元里塞指令。
var unitFieldOK = regexp.MustCompile(`^[A-Za-z0-9._@/-]+$`)

func checkUnitField(label, value string) error {
	if value == "" {
		return fmt.Errorf("%s 为空，不敢写单元文件", label)
	}
	if !unitFieldOK.MatchString(value) {
		return fmt.Errorf("%s 含非法字符（只允许字母数字与 . _ @ / -）：%q", label, value)
	}
	return nil
}

// buildUnit 按「运行 daemon 的那个用户」和「当前二进制的真实路径」填模板。
func buildUnit(env Env) (unitSpec, error) {
	name, uid, home, group, err := env.LookupUser()
	if err != nil {
		return unitSpec{}, fmt.Errorf("查不到当前用户，无法填单元文件: %w", err)
	}
	exec, err := env.Executable()
	if err != nil || exec == "" {
		return unitSpec{}, errors.New("取不到当前二进制的路径，ExecStart 不敢瞎填")
	}
	for _, f := range []struct {
		label string
		value string
	}{
		{"User", name}, {"UID", uid}, {"HOME", home}, {"Group", group}, {"ExecStart", exec},
	} {
		if err := checkUnitField(f.label, f.value); err != nil {
			return unitSpec{}, err
		}
	}
	content := fillUnitTemplate(string(unitTemplate), name, uid, home, group, exec)
	return unitSpec{content: []byte(content), user: name, group: group, exec: exec}, nil
}

// unitState 返回要写的单元内容，以及「不能写」的原因（既有文件内容不同）。
//
// 绝不静默覆盖用户自己改过的单元：内容不同就把差异摘要摆出来，让人自己决定。
func unitState(env Env) (unitSpec, []byte, string) {
	spec, err := buildUnit(env)
	if err != nil {
		return unitSpec{}, nil, err.Error()
	}
	existing, readErr := env.ReadFile(env.UnitPath)
	switch {
	case readErr == nil:
		if !bytes.Equal(existing, spec.content) {
			return spec, existing, "已存在 " + env.UnitPath + "，内容与本次模板不同，没有覆盖。" +
				"请手工处理（备份或删除后重跑这条动作）。差异摘要：" + diffSummary(existing, spec.content)
		}
		return spec, existing, ""
	case errors.Is(readErr, fs.ErrNotExist):
		return spec, nil, ""
	default:
		return unitSpec{}, nil, "读不到既有单元 " + env.UnitPath + "：" + readErr.Error()
	}
}

// applyUnit 把单元文件写进 /etc/systemd/system（既有内容不同就失败，不覆盖）。
func applyUnit(env Env) (Applied, error) {
	spec, _, problem := unitState(env)
	if problem != "" {
		return Applied{}, errors.New(problem)
	}
	path := env.UnitPath
	mode := unitMode
	if fi, err := env.Stat(path); err == nil {
		mode = fi.Mode().Perm() // 内容一致时保留既有权限位
	}
	if err := fsutil.WriteAtomically(path, spec.content, mode); err != nil {
		return Applied{}, fmt.Errorf("写 %s 失败: %w", path, err)
	}
	note := "已写入 " + path + "（User=" + spec.user + "，Group=" + spec.group +
		"，ExecStart=" + spec.exec + "）。"
	if spec.user == "root" {
		note += "注意：daemon 现在以 root 运行，单元文件也是 root 身份；想用工作站用户运行，请改 User/Group 后 systemctl daemon-reload。"
	}
	return Applied{Output: note}, nil
}

// fillUnitTemplate 填模板：Group/User/ExecStart 各自单独替换（都含同一个用户名占位符，
// 泛替换会把 Group 也写成用户名——主组名不同的机器上直接起不来）。
func fillUnitTemplate(tpl, name, uid, home, group, exec string) string {
	tpl = strings.ReplaceAll(tpl, "Group="+unitUserPlaceholder, "Group="+group)
	tpl = strings.ReplaceAll(tpl, "User="+unitUserPlaceholder, "User="+name)
	tpl = strings.ReplaceAll(tpl, "ExecStart=/usr/local/bin/ai-stationd", "ExecStart="+exec)
	tpl = strings.ReplaceAll(tpl, "/home/"+unitUserPlaceholder, strings.TrimRight(home, "/"))
	tpl = strings.ReplaceAll(tpl, unitUserPlaceholder, name)
	tpl = strings.ReplaceAll(tpl, unitUIDPlaceholder, uid)
	return tpl
}

// diffSummary 给出两份单元文件的差异摘要（最多各 3 行、每行 80 字符），
// 放进 blockedReason / 步骤输出里，不把整个文件倒给用户。
func diffSummary(old, want []byte) string {
	oldSet := lineSet(old)
	wantSet := lineSet(want)
	missing := diffLines(want, oldSet)
	extra := diffLines(old, wantSet)
	parts := make([]string, 0, 2)
	if len(missing) > 0 {
		parts = append(parts, "模板里有而现有文件没有："+strings.Join(missing, " | "))
	}
	if len(extra) > 0 {
		parts = append(parts, "现有文件里有而模板没有："+strings.Join(extra, " | "))
	}
	if len(parts) == 0 {
		return "行序不同"
	}
	out := strings.Join(parts, "；")
	if r := []rune(out); len(r) > 400 {
		out = string(r[:400]) + "…（已截断）"
	}
	return out
}

func lineSet(b []byte) map[string]bool {
	set := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
			set[t] = true
		}
	}
	return set
}

// diffLines 返回 b 里出现过、但不在 set 里的行（去重、最多 3 条、每条最多 80 字符）。
func diffLines(b []byte, set map[string]bool) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || set[t] || seen[t] {
			continue
		}
		seen[t] = true
		if r := []rune(t); len(r) > 80 {
			t = string(r[:80]) + "…"
		}
		out = append(out, t)
		if len(out) == 3 {
			break
		}
	}
	return out
}

func octal(m os.FileMode) string { return "0" + strconv.FormatUint(uint64(m), 8) }

// evalSymlinks 便于测试替换（生产就是 filepath.EvalSymlinks）。
var evalSymlinks = filepath.EvalSymlinks
