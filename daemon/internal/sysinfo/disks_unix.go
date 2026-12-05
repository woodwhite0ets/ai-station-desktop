//go:build linux || darwin

package sysinfo

import (
	"strings"
	"syscall"
)

// statfsOf 返回挂载点的总量与可用量（字节）。
func statfsOf(mount string) (total, free uint64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(mount, &st); err != nil {
		return 0, 0, false
	}
	bsize := uint64(st.Bsize)
	if bsize <= 0 {
		return 0, 0, false
	}
	blocks := uint64(st.Blocks)
	bavail := uint64(st.Bavail)
	if bavail > blocks {
		return 0, 0, false
	}
	return blocks * bsize, bavail * bsize, true
}

// Disks 返回给定挂载点的水位；不存在的挂载点会被跳过。
func Disks(mounts []string) []Disk {
	known := mountedPaths("/proc/mounts")
	out := make([]Disk, 0, len(mounts))
	for _, m := range mounts {
		m = strings.TrimSpace(m)
		if m == "" || !known[m] {
			continue
		}
		total, free, ok := statfsOf(m)
		if !ok || total == 0 || free > total {
			continue
		}
		used := total - free
		out = append(out, Disk{
			Mount:      m,
			TotalBytes: total,
			UsedBytes:  used,
			UsedPct:    round1(float64(used) / float64(total) * 100),
		})
	}
	return out
}
