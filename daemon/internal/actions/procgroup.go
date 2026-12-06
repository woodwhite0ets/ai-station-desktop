package actions

import (
	"os/exec"
	"time"

	"ai-station-desktop/daemon/internal/execute"
)

// 进程组终止的实现搬到 internal/execute（`stack apply` 与动作共用同一份）。
// 这里保留三个同名的薄壳：本包的测试直接验「SIGTERM 必须发到整组」这条红线。

func setProcessGroup(cmd *exec.Cmd) { execute.SetProcessGroup(cmd) }

func terminateProcessGroup(cmd *exec.Cmd, grace time.Duration) error {
	return execute.TerminateProcessGroup(cmd, grace)
}

func killProcessGroup(cmd *exec.Cmd) { execute.KillProcessGroup(cmd) }
