package actions

import (
	"fmt"
	"path/filepath"
	"strings"
)

// 这一条是提权通道最关键的防线：**规则本身是一条持久授权**。
//
// 如果 /etc/sudoers.d/ai-stationd 里写的是「允许 <daemon 用户> 以 root 运行
// /home/<daemon 用户>/.local/bin/pacman」，那用户随时可以改写那个文件 → 等于把 root
// 交给他自己。所以进规则的每一条绝对路径都必须证明：root 拥有、且非 root 不可写。

// trustExecutable 校验一个候选可执行路径，返回可以写进规则的形态。
//
// 要求：
//  1. 绝对路径，且字符集安全（sudoers 表达得了；不能有空格、引号、换行、控制字符、通配）；
//  2. 解析符号链接后的真实路径与它每一级父目录，都是 root 所有且组/其他不可写；
//  3. 原始路径的父目录链同样可信（否则别人可以在可写目录里放一个同名链接）；
//  4. 文件本身有可执行位、组/其他不可写。
func trustExecutable(env Env, path string) (string, error) {
	// 零值 Env（例如直接调用 RenderSudoRule 的测试或脚本）也要 fail closed，不能 panic。
	env = env.withDefaults()
	path = strings.TrimSpace(path)
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("%q 不是绝对路径", path)
	}
	if !sudoTokenOK.MatchString(path) {
		return "", fmt.Errorf("%q 含 sudoers 表达不了的字符（空格 / 引号 / 换行 / 控制字符 / 通配等）", path)
	}
	resolved, err := env.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%q 解析符号链接失败：%w", path, err)
	}
	if resolved != path {
		// 链接自己的目录也必须可信：否则别人能把它重指到别处。
		if err := trustDirChain(env, filepath.Dir(path)); err != nil {
			return "", fmt.Errorf("符号链接所在目录不可信：%w", err)
		}
	}
	if err := trustDirChain(env, filepath.Dir(resolved)); err != nil {
		return "", err
	}
	fi, err := env.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("%q 读不到：%w", resolved, err)
	}
	if fi.IsDir() {
		return "", fmt.Errorf("%q 是目录，不是可执行文件", resolved)
	}
	uid, ok := fileUID(fi)
	if !ok {
		return "", fmt.Errorf("%q 的所有者查不出来（fail closed）", resolved)
	}
	if uid != 0 {
		return "", fmt.Errorf("%q 不是 root 所有（uid=%d）：用户可写的路径不能进 root 免密规则", resolved, uid)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("%q 可被组/其他用户写（mode=%o）", resolved, fi.Mode().Perm())
	}
	if fi.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%q 没有可执行位（mode=%o）", resolved, fi.Mode().Perm())
	}
	return path, nil
}

// trustDirChain 逐级检查目录链：每一级都要 root 所有、且组/其他不可写。
func trustDirChain(env Env, dir string) error {
	env = env.withDefaults()
	for {
		clean := filepath.Clean(dir)
		if clean == "/" || clean == "." || clean == "" {
			return nil
		}
		fi, err := env.Stat(clean)
		if err != nil {
			return fmt.Errorf("目录 %q 读不到：%w", clean, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%q 不是目录", clean)
		}
		uid, ok := fileUID(fi)
		if !ok {
			return fmt.Errorf("目录 %q 的所有者查不出来（fail closed）", clean)
		}
		if uid != 0 {
			return fmt.Errorf("目录 %q 不是 root 所有（uid=%d）：放在用户可写目录里的命令不能进 root 免密规则", clean, uid)
		}
		if fi.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("目录 %q 可被组/其他用户写（mode=%o）", clean, fi.Mode().Perm())
		}
		dir = filepath.Dir(clean)
	}
}
