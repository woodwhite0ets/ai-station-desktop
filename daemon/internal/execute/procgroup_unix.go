//go:build unix

package execute

import (
	"os/exec"
	"syscall"
	"time"
)

// 进程组：daemon 只跑「会 fork 的工具」（apt-get → dpkg → …），所以终止必须整组。
//
// 只杀父进程的后果是实测过的：孙进程存活 → 继续持有 /var/lib/dpkg/lock-frontend →
// 之后每次装包都报 "Could not get lock"，而 daemon 只会说「退出码 100」。

// SetProcessGroup 让子进程自成一个进程组（pgid == 子进程 pid）。
func SetProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// TerminateProcessGroup 是 ctx 到期时的取消动作：SIGTERM 整组，宽限期后 SIGKILL 整组。
//
// 用后台 goroutine 补第二段：apt/dpkg 收到 SIGTERM 需要一个窗口自己 release 锁，
// 立即 SIGKILL 会把包留在 half-installed。宽限期结束再整组强杀，保证不留孤儿。
func TerminateProcessGroup(cmd *exec.Cmd, grace time.Duration) error {
	if cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	go func() {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		<-timer.C
		// pgid 就是刚刚那个 pid；宽限期后才可能被系统回收，窗口内复用概率可忽略。
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}()
	return nil
}

// KillProcessGroup 立刻强杀整组：父进程退出后组里可能还有残留孙进程。
func KillProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// DetachFromTerminal 让子进程自成一个新会话：脱离控制终端，父进程退出（或终端关掉）
// 都不会把它带走。只用于「本机没有 systemd，降级直接后台启动」那一种情形。
func DetachFromTerminal(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
