package actions

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// 提权通道（契约 §11「提权通道」）：daemon 从不自己提权，只**生成**一份精确的
// sudoers 片段交给用户，由用户自己以 root 安装一次。装好之后，需要 root 的动作才走
// `sudo -n -- <固定 argv>`。
//
// 三条硬约束（违反即打回）：
//   - 本文件**绝不写** /etc/sudoers.d：只渲染字符串，installCommand 是给用户复制的文本；
//   - 内容里不出现 ALL、不出现通配 *、每条命令都是绝对路径（exec.LookPath 解析结果）；
//   - 解析不到的动作就不进规则，并在响应里说明（omitted）。
const (
	// SudoersPath 是这份片段要落到的地方（SudoersPath 只被渲染与 Stat，绝不被本进程写）。
	SudoersPath = "/etc/sudoers.d/ai-stationd"
	// SudoAlias 是规则里的 Cmnd_Alias 名（大写，sudoers 要求）。
	SudoAlias = "AI_STATION_OPS"
	// SudoFileMode 是安装后的权限位（sudoers.d 里的文件必须 0440 且 root 所有）。
	SudoFileMode = "0440"
)

// SudoRule 是「准备就绪、等用户一次性授权」的 sudoers 片段。
type SudoRule struct {
	// Path 是目标路径；本进程不会创建它。
	Path string `json:"path"`
	// Mode 是安装后的权限位（0440）。
	Mode string `json:"mode"`
	// Content 是完整文件内容（用户复制或按 InstallCommand 安装）。
	Content string `json:"content"`
	// SHA256 是 Content 的摘要，便于事后核对文件有没有被改过。
	SHA256 string `json:"sha256"`
	// InstallCommand 是给用户复制的一行：sudo install -m 0440 /dev/stdin … <<'EOF'。
	InstallCommand string `json:"installCommand"`
	// RevertCommand 是收回授权的唯一动作：删掉那个文件。
	RevertCommand string `json:"revertCommand"`
	// Omitted 列出没有进规则的命令及原因（认不出发行版 / 二进制解析不到）。
	Omitted []string `json:"omitted"`
	// Commands 是规则里允许的绝对路径命令（给 doctor 比对 sudo -n -l 用）。
	Commands []string `json:"-"`
}

// sudoTokenOK 限制命令与字段里允许出现的字符：命令按空格拆开逐段校验，
// 不允许出现 *, ;, ,, $, 反引号, 换行这些能让 sudoers 语义跑偏的东西。
var sudoTokenOK = regexp.MustCompile(`^[A-Za-z0-9._@/:=+-]+$`)

// RenderSudoRule 按本机发行版与真实二进制路径渲染 sudoers 片段。
//
// 主机字段写**本机主机名**而不是 ALL：即使在这一层也不给「所有主机都适用」。
func RenderSudoRule(env Env) (SudoRule, error) {
	env = env.withDefaults()
	user, _, _, _, err := env.LookupUser()
	if err != nil {
		return SudoRule{}, fmt.Errorf("查不到运行 daemon 的用户: %w", err)
	}
	if err := checkUnitField("用户", user); err != nil {
		return SudoRule{}, err
	}
	host, err := env.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return SudoRule{}, errors.New("取不到本机主机名：sudoers 的主机字段不敢瞎填")
	}
	host = strings.TrimSpace(host)
	if err := checkUnitField("主机名", host); err != nil {
		return SudoRule{}, err
	}

	cmds, omitted := sudoCommands(env)
	if len(cmds) == 0 {
		return SudoRule{}, errors.New("没有一条命令能解析到绝对路径，不生成空规则：" + strings.Join(omitted, "；"))
	}

	content := renderSudoContent(user, host, cmds)
	if err := validateSudoContent(content, cmds); err != nil {
		return SudoRule{}, err
	}
	sum := sha256.Sum256([]byte(content))
	rule := SudoRule{
		Path:    SudoersPath,
		Mode:    SudoFileMode,
		Content: content,
		SHA256:  hex.EncodeToString(sum[:]),
		// 刻意不用 heredoc：内容里的换行/引号一旦没被正确处理，用户复制粘贴就会执行注入行。
		// printf 的每一行都是单引号参数（内部 ' 用 '\'' 转义），整条命令只有一行。
		InstallCommand: buildInstallCommand(SudoersPath, SudoFileMode, content),
		RevertCommand:  "sudo rm -f " + SudoersPath,
		Commands:       cmds,
		Omitted:        omitted,
	}
	if rule.Omitted == nil {
		rule.Omitted = []string{}
	}
	return rule, nil
}

// sudoCommands 渲染允许的绝对路径命令。
//
// 认不出发行版、二进制解析不到、**或者解析到的路径不可信**（用户可写 / 非 root 所有 /
// 组可写 / 符号链接指向用户目录）→ 该条命令不进规则，原因记在 omitted 里。
func sudoCommands(env Env) (cmds []string, omitted []string) {
	d := env.distro()

	// trusted 解析并校验一个二进制，成功返回可以写进规则的前缀。
	trusted := func(bin string) (string, bool) {
		path, err := env.LookPath(bin)
		if err != nil || path == "" {
			omitted = append(omitted, "找不到 "+bin+"：相关命令没有进规则")
			return "", false
		}
		clean, err := trustExecutable(env, path)
		if err != nil {
			omitted = append(omitted, bin+" 的路径不可信，没有进规则："+err.Error())
			return "", false
		}
		return clean, true
	}

	switch d.Family {
	case FamilyDebian:
		if path, ok := trusted("apt-get"); ok {
			cmds = append(cmds, path+" update")
			for _, pkgs := range [][]string{{"curl"}, {"nodejs", "npm"}, {"git"}} {
				cmds = append(cmds, path+" install -y "+strings.Join(pkgs, " "))
			}
		}
	case FamilyArch, FamilyFedora:
		bin, prefix := "pacman", []string{"-S", "--noconfirm"}
		if d.Family == FamilyFedora {
			bin, prefix = "dnf", []string{"install", "-y"}
		}
		if path, ok := trusted(bin); ok {
			for _, pkgs := range [][]string{{"curl"}, {"nodejs", "npm"}, {"git"}} {
				cmds = append(cmds, path+" "+strings.Join(append(fixture(prefix...), pkgs...), " "))
			}
		}
	default:
		omitted = append(omitted, "认不出发行版（/etc/os-release 的 ID / ID_LIKE 不在支持列表）：三条装包命令没有进规则")
	}

	if path, ok := trusted(systemctlBin); ok {
		cmds = append(cmds, path+" daemon-reload", path+" enable --now ai-stationd.service")
	}
	return cmds, omitted
}

// renderSudoContent 的内容必须**确定性**：同样的发行版/用户/主机名/路径，
// 每次都渲染出同一份字节。否则「文件内容与当前生成一致」这条自证永远失败
// （时间戳差一秒就变），启动日志里的 sha256 也会每次都变。
func renderSudoContent(user, host string, cmds []string) string {
	var b strings.Builder
	b.WriteString("# 由 ai-stationd 生成：这是用户对系统的一次性授权。\n")
	b.WriteString("# 只允许下面这些固定命令；删除本文件即可收回授权（" + "sudo rm -f " + SudoersPath + "）。\n")
	b.WriteString("# 主机字段绑定本机 " + host + "：改了主机名请重新生成（动作 enable.privileged）。\n")
	b.WriteString("Cmnd_Alias " + SudoAlias + " = " + strings.Join(cmds, ", ") + "\n")
	b.WriteString(user + " " + host + " = (root) NOPASSWD: " + SudoAlias + "\n")
	return b.String()
}

// validateSudoContent 是规则的自证（不依赖 visudo）：没有 ALL、没有通配、命令都是绝对路径。
func validateSudoContent(content string, cmds []string) error {
	if strings.Contains(content, "ALL") {
		return errors.New("生成的规则里出现了 ALL（不允许：规则必须精确到命令）")
	}
	if strings.Contains(content, "*") {
		return errors.New("生成的规则里出现了通配 *（不允许：规则必须精确到命令）")
	}
	if !strings.HasSuffix(content, "\n") {
		return errors.New("生成的规则必须以换行结尾")
	}
	if len(cmds) == 0 {
		return errors.New("规则里没有任何命令")
	}
	for _, c := range cmds {
		// 整条命令先查「不能有换行/制表符/控制字符」：strings.Fields 会把它们当分隔符吃掉，
		// 只逐 token 校验会漏掉「路径里带 \nEOF\n」这类注入（复审实测过）。
		if strings.ContainsAny(c, "\n\r\t") || !isPrintableASCII(c) {
			return fmt.Errorf("规则里的命令含换行/控制字符/非 ASCII：%q", c)
		}
		parts := strings.Fields(c)
		if len(parts) == 0 {
			return fmt.Errorf("规则里有空命令")
		}
		// 第一段必须是安全的绝对路径：带空格的路径会被 sudoers 读成「命令 + 参数」，语义全变。
		if !strings.HasPrefix(parts[0], "/") || !sudoTokenOK.MatchString(parts[0]) {
			return fmt.Errorf("规则里的命令路径不安全（必须是无空格/引号/通配的绝对路径）：%q", parts[0])
		}
		for _, token := range parts[1:] {
			if !sudoTokenOK.MatchString(token) {
				return fmt.Errorf("规则里的命令参数含非法字符：%q（整条：%q）", token, c)
			}
		}
	}
	return nil
}

// isPrintableASCII 只允许可打印 ASCII：sudoers 里出现中文/emoji 之类只可能是注入。
func isPrintableASCII(s string) bool {
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}

// ShortSHA 给日志与界面用的短摘要。
func (r SudoRule) ShortSHA() string {
	if len(r.SHA256) < 12 {
		return r.SHA256
	}
	return r.SHA256[:12]
}

// buildInstallCommand 生成「用户复制粘贴一次」的安装命令。
//
// 必须是**单行**：内容里的换行只出现在 printf 的单引号参数里，粘贴时不会被 shell 当成
// 新命令执行（heredoc 一旦被内容里的 EOF 打断就是这个后果）。
func buildInstallCommand(path, mode, content string) string {
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	args := make([]string, 0, len(lines))
	for _, line := range lines {
		args = append(args, shellQuote(line))
	}
	return "printf '%s\\n' " + strings.Join(args, " ") +
		" | sudo tee " + path + " >/dev/null && sudo chmod " + mode + " " + path
}

// shellQuote 是最小但正确的单引号转义：把 ' 变成 '\”。
//
// 内容里其实不允许出现任何引号（命令与字段都过字符白名单），这里是第二道保险。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
