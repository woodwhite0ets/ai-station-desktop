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
		Path:           SudoersPath,
		Mode:           SudoFileMode,
		Content:        content,
		SHA256:         hex.EncodeToString(sum[:]),
		InstallCommand: "sudo install -m " + SudoFileMode + " /dev/stdin " + SudoersPath + " <<'EOF'\n" + content + "EOF",
		RevertCommand:  "sudo rm -f " + SudoersPath,
		Commands:       cmds,
		Omitted:        omitted,
	}
	if rule.Omitted == nil {
		rule.Omitted = []string{}
	}
	return rule, nil
}

// sudoCommands 渲染允许的绝对路径命令。认不出/解析不到的动作不进规则，但会记在 omitted 里。
func sudoCommands(env Env) (cmds []string, omitted []string) {
	d := env.distro()
	cmdFor := func(bin string, pkgArgs []string) bool {
		path, err := env.LookPath(bin)
		if err != nil || path == "" {
			return false
		}
		cmds = append(cmds, path+" "+strings.Join(pkgArgs, " "))
		return true
	}
	switch d.Family {
	case FamilyDebian:
		if path, err := env.LookPath("apt-get"); err == nil && path != "" {
			cmds = append(cmds, path+" update")
			for _, pkgs := range [][]string{{"curl"}, {"nodejs", "npm"}, {"git"}} {
				cmds = append(cmds, path+" install -y "+strings.Join(pkgs, " "))
			}
		} else {
			omitted = append(omitted, "找不到 apt-get：Debian 系的三条装包命令没有进规则")
		}
	case FamilyArch:
		for _, pkgs := range [][]string{{"curl"}, {"nodejs", "npm"}, {"git"}} {
			if !cmdFor("pacman", append([]string{"-S", "--noconfirm"}, pkgs...)) {
				omitted = append(omitted, "找不到 pacman：Arch 系的装包命令没有进规则")
				break
			}
		}
	case FamilyFedora:
		for _, pkgs := range [][]string{{"curl"}, {"nodejs", "npm"}, {"git"}} {
			if !cmdFor("dnf", append([]string{"install", "-y"}, pkgs...)) {
				omitted = append(omitted, "找不到 dnf：Fedora 系的装包命令没有进规则")
				break
			}
		}
	default:
		omitted = append(omitted, "认不出发行版（/etc/os-release 的 ID / ID_LIKE 不在支持列表）：三条装包命令没有进规则")
	}
	if path, err := env.LookPath(systemctlBin); err == nil && path != "" {
		cmds = append(cmds, path+" daemon-reload", path+" enable --now ai-stationd.service")
	} else {
		omitted = append(omitted, "找不到 systemctl：开机自启的两条命令没有进规则")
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
		if !strings.HasPrefix(c, "/") {
			return fmt.Errorf("规则里的命令不是绝对路径：%q", c)
		}
		for _, token := range strings.Fields(c) {
			if !sudoTokenOK.MatchString(token) {
				return fmt.Errorf("规则里的命令含非法字符：%q（整条：%q）", token, c)
			}
		}
	}
	return nil
}

// ShortSHA 给日志与界面用的短摘要。
func (r SudoRule) ShortSHA() string {
	if len(r.SHA256) < 12 {
		return r.SHA256
	}
	return r.SHA256[:12]
}
