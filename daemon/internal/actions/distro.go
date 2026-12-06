package actions

import "strings"

// 发行版判定与装包命令分派。
//
// 只认 Debian / Arch / Fedora 三种包管理器；认不出来就 available:false +
// 「不认识的发行版，请手动安装」，绝不瞎猜命令（契约 §11）。
const osReleasePath = "/etc/os-release"

// Family 是装包方式（不是发行版名字）。
type Family string

const (
	FamilyDebian  Family = "debian"
	FamilyArch    Family = "arch"
	FamilyFedora  Family = "fedora"
	FamilyUnknown Family = ""
)

// Distro 是 /etc/os-release 里与本功能相关的那几个字段。
type Distro struct {
	ID     string
	Like   string
	Pretty string
	Family Family
}

// ParseOSRelease 解析 /etc/os-release（KEY=VALUE，值可带引号）。
func ParseOSRelease(b []byte) Distro {
	fields := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		fields[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	d := Distro{ID: fields["ID"], Like: fields["ID_LIKE"], Pretty: fields["PRETTY_NAME"]}
	d.Family = familyOf(d.ID, d.Like)
	return d
}

// familyOf 先看 ID，再看 ID_LIKE 的每一个词（Debian 衍生版、Omarchy 这类都靠 ID_LIKE）。
func familyOf(id, like string) Family {
	tokens := []string{strings.ToLower(strings.TrimSpace(id))}
	tokens = append(tokens, strings.Fields(strings.ToLower(like))...)
	for _, t := range tokens {
		switch t {
		case "debian", "ubuntu", "linuxmint", "raspbian", "pop", "elementary", "kali", "deepin", "devuan", "neon":
			return FamilyDebian
		case "arch", "archlinux", "manjaro", "endeavouros", "omarchy", "garuda", "cachyos":
			return FamilyArch
		case "fedora", "rhel", "centos", "rocky", "almalinux", "ol", "amzn", "nobara":
			return FamilyFedora
		}
	}
	return FamilyUnknown
}

// installSteps 返回装包的固定 argv 序列；未知发行版返回 nil（调用方必须当成不可用）。
func (d Distro) installSteps(pkgs []string) []Step {
	joined := strings.Join(pkgs, " ")
	switch d.Family {
	case FamilyDebian:
		return []Step{
			{Title: "更新包索引", Argv: fixture("apt-get", "update")},
			{Title: "安装 " + joined, Argv: fixture(append([]string{"apt-get", "install", "-y"}, pkgs...)...)},
		}
	case FamilyArch:
		return []Step{
			{Title: "安装 " + joined, Argv: fixture(append([]string{"pacman", "-S", "--noconfirm"}, pkgs...)...)},
		}
	case FamilyFedora:
		return []Step{
			{Title: "安装 " + joined, Argv: fixture(append([]string{"dnf", "install", "-y"}, pkgs...)...)},
		}
	}
	return nil
}

// manualInstall 是给用户复制的手工命令（只出现在给人看的文字里，从不执行）。
func (d Distro) manualInstall(pkgs []string) string {
	joined := strings.Join(pkgs, " ")
	switch d.Family {
	case FamilyDebian:
		return "sudo apt-get install -y " + joined
	case FamilyArch:
		return "sudo pacman -S --noconfirm " + joined
	case FamilyFedora:
		return "sudo dnf install -y " + joined
	}
	return ""
}

// fixture 复制一份 argv，避免不同动作共享底层数组（切片 append 最容易踩的坑）。
func fixture(args ...string) []string {
	out := make([]string, len(args))
	copy(out, args)
	return out
}
