//go:build !unix

package apply

import "os"

// 非 Unix 平台取不到所有者：返回 ok=false，调用方按「不校验」处理
// （daemon 只发布 Linux 二进制，这里只为 `go build` 能过）。
func fileOwner(os.FileInfo) (uint32, bool) { return 0, false }
