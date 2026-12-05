//go:build !linux && !darwin

package sysinfo

// 非 Linux/darwin 平台没有 /proc 与 statfs：水位采集如实返回空，
// 由前端显示「该平台不支持」而不是伪造 0%。

// Disks 在非 Linux/darwin 平台返回空列表。
func Disks(mounts []string) []Disk { return nil }
