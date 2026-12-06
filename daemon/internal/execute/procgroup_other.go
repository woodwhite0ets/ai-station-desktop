//go:build !unix

package execute

import (
	"os/exec"
	"time"
)

// 非 Unix 平台（daemon 只发布 Linux 二进制，这里只为 `go build` 能过）：
// 没有进程组语义，退化成只杀直接子进程。

// SetProcessGroup：非 Unix 平台没有进程组语义，什么都不做。
func SetProcessGroup(*exec.Cmd) {}

// TerminateProcessGroup 退化成只杀直接子进程。
func TerminateProcessGroup(cmd *exec.Cmd, _ time.Duration) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// KillProcessGroup 退化成只杀直接子进程。
func KillProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

// DetachFromTerminal：非 Unix 平台没有会话语义，退化成什么都不做。
func DetachFromTerminal(*exec.Cmd) {}
