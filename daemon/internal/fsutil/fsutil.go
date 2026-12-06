// Package fsutil 只做一件事：把配置类 JSON 原子地写回磁盘。
//
// 做法固定（同目录临时文件 → fsync → rename）：进程写到一半被杀、
// 或磁盘写满时，用户原来的配置文件仍然是完整的，不会出现半截 JSON。
package fsutil

import (
	"os"
	"path/filepath"
)

// WriteAtomically 把 data 原子写到 path（目录不存在则创建）。
// 临时文件与目标同目录，保证 rename 不跨文件系统。
func WriteAtomically(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".write-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
