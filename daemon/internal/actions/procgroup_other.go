//go:build !unix

package actions

import (
	"os/exec"
	"time"
)

// 非 Unix 平台（daemon 只发布 Linux 二进制，这里只为 `go build` 能过）：
// 没有进程组语义，退化成只杀直接子进程。

func setProcessGroup(*exec.Cmd) {}

func terminateProcessGroup(cmd *exec.Cmd, _ time.Duration) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
