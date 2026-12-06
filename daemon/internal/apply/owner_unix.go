//go:build unix

package apply

import (
	"os"
	"syscall"
)

// fileOwner 取文件所有者的 uid：caller-keys.json 必须是当前用户自己写的，
// 别人的文件（哪怕权限看着对）也不读（契约 §2.6 规则 7）。
func fileOwner(fi os.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, false
	}
	return st.Uid, true
}
