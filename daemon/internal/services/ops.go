// 受控运维动作（契约 §7）：只看日志、只重启白名单内的服务。
//
// 硬边界：
//  1. 只接受清单里存在的 id —— 绝不把 URL 里的字符串当 unit 名或容器名执行；
//  2. 参数固定，命令固定，不拼 shell；
//  3. sshd / wireguard / 网络栈等「重启就把自己锁在门外」的单元一律拒绝。
package services

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound / ErrForbidden / ErrUnavailable 供 handler 映射成 404 / 403 / 200+available:false。
var (
	ErrNotFound    = errors.New("服务不在清单内")
	ErrForbidden   = errors.New("该服务被禁止从界面重启")
	ErrUnavailable = errors.New("本机缺少执行该动作的工具")
)

// 重启黑名单：单元名（去 .service 后）命中这些前缀就拒绝。
var restartDeniedPrefixes = []string{
	"ssh", // sshd / ssh.socket / ssh@
	"sshd",
	"wg-quick@", // WireGuard 隧道
	"wireguard",
	"network", // networking / systemd-networkd / NetworkManager
	"systemd-networkd",
	"firewalld",
	"ufw",
	"docker.socket",
	"containerd",
}

// RestartDenied 报告某条目是否被禁止重启，并给出原因。
func RestartDenied(it Item) (bool, string) {
	if it.Kind == "cmd" {
		return true, "该条目只是命令行探针，没有可重启的单元"
	}
	if it.Unit == "" {
		return true, "该条目没有可重启的单元"
	}
	base := strings.ToLower(strings.TrimSuffix(it.Unit, ".service"))
	id := strings.ToLower(it.ID)
	for _, p := range restartDeniedPrefixes {
		if strings.HasPrefix(base, p) || strings.HasPrefix(id, p) {
			return true, "重启会切断远程通道（" + it.Unit + "），请到本机终端处理"
		}
	}
	return false, ""
}

// Ops 执行受控运维动作；Exec 可注入便于测试。
type Ops struct {
	Loader  *Loader
	Exec    func(ctx context.Context, name string, args ...string) ([]byte, error)
	Timeout time.Duration
}

func (o *Ops) exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	if o.Exec != nil {
		return o.Exec(ctx, name, args...)
	}
	to := o.Timeout
	if to <= 0 {
		to = 10 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return out, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		if _, lookErr := exec.LookPath(name); lookErr != nil {
			return nil, fmt.Errorf("%w: %s", ErrUnavailable, name)
		}
		return out, err
	}
	return out, nil
}

// Logs 返回某条目的最近 lines 行日志（上限 200）。
func (o *Ops) Logs(ctx context.Context, id string, lines int) (Item, []string, error) {
	it, ok := o.Loader.Lookup(id)
	if !ok {
		return Item{}, nil, ErrNotFound
	}
	if lines <= 0 {
		lines = 50
	}
	if lines > 200 {
		lines = 200
	}
	n := strconv.Itoa(lines)

	var args []string
	switch it.Kind {
	case "docker":
		args = []string{"logs", "--tail", n, it.Unit}
	case "user":
		args = []string{"--user", "-u", it.Unit, "-n", n, "--no-pager", "-o", "cat"}
	default:
		args = []string{"-u", it.Unit, "-n", n, "--no-pager", "-o", "cat"}
	}
	bin := "journalctl"
	if it.Kind == "docker" {
		bin = "docker"
	}

	out, err := o.exec(ctx, bin, args...)
	if err != nil && len(out) == 0 {
		return it, nil, err
	}
	// journalctl 在单元有历史失败时可能非零退出但仍有内容：有内容就返回内容。
	text := strings.TrimRight(string(out), "\n")
	if text == "" {
		return it, []string{}, nil
	}
	return it, strings.Split(text, "\n"), nil
}

// Restart 重启清单内的服务（黑名单直接拒绝）。
func (o *Ops) Restart(ctx context.Context, id string) (Item, error) {
	it, ok := o.Loader.Lookup(id)
	if !ok {
		return Item{}, ErrNotFound
	}
	if denied, reason := RestartDenied(it); denied {
		return it, fmt.Errorf("%w：%s", ErrForbidden, reason)
	}

	var bin string
	var args []string
	switch it.Kind {
	case "docker":
		bin, args = "docker", []string{"restart", it.Unit}
	case "user":
		bin, args = "systemctl", []string{"--user", "restart", it.Unit}
	default:
		bin, args = "systemctl", []string{"restart", it.Unit}
	}
	if _, err := o.exec(ctx, bin, args...); err != nil {
		return it, err
	}
	return it, nil
}
