//go:build unix

package actions

import (
	"os"
	"syscall"
)

// fileUID 取文件所有者的 uid：进 root 免密规则的路径必须是 root 所有。
func fileUID(fi os.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, false
	}
	return st.Uid, true
}
