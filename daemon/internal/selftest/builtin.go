// 内置自检（ARCHITECTURE §6.2）：没有外部 selftest 命令时也要能回答
// 「这台机器现在还好吗」，而不是一句「未配置」。
//
// 只做通用、可解释、无副作用的检查：根分区水位、内存水位、SSH 存活、容器运行时存活。
// 外部命令（selftest --json）配了就以外部为准，本文件即自动让位。
package selftest

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"ai-station-desktop/daemon/internal/sysinfo"
)

// 水位阈值：默认口径，宁可报警也不要等磁盘塞满。
const (
	diskWarnPct    = 85.0
	memWarnPct     = 90.0
	builtinTimeout = 3 * time.Second
)

// Builtin 执行内置检查。
type Builtin struct {
	// Mount 要检查的挂载点，默认 "/"。
	Mount string
	// Exec 便于测试注入；默认 exec.CommandContext。
	Exec func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Now 便于测试固定时间。
	Now func() time.Time
}

func (b Builtin) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b Builtin) exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	if b.Exec != nil {
		return b.Exec(ctx, name, args...)
	}
	cctx, cancel := context.WithTimeout(ctx, builtinTimeout)
	defer cancel()
	return exec.CommandContext(cctx, name, args...).Output()
}

// unitActive 返回单元是否 active；命令不存在返回 ok=false 表示「判不了」。
func (b Builtin) unitActive(ctx context.Context, kind, unit string) (active bool, judgeable bool) {
	args := []string{"is-active", "--quiet", unit}
	if kind == "user" {
		args = []string{"--user", "is-active", "--quiet", unit}
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false, false
	}
	_, err := b.exec(ctx, "systemctl", args...)
	return err == nil, true
}

// Run 执行内置检查并返回与契约一致的 Result。
func (b Builtin) Run(ctx context.Context) Result {
	mount := b.Mount
	if mount == "" {
		mount = "/"
	}
	cases := make([]Case, 0, 4)

	// 1. 根分区水位
	disks := sysinfo.Disks([]string{mount})
	if len(disks) == 0 {
		cases = append(cases, Case{Name: "磁盘水位可读", OK: false, Detail: mount + " 读不到用量"})
	} else {
		d := disks[0]
		cases = append(cases, Case{
			Name:   "磁盘水位安全",
			OK:     d.UsedPct < diskWarnPct,
			Detail: formatPct(d.Mount, d.UsedPct, diskWarnPct),
		})
	}

	// 2. 内存水位
	mem := sysinfo.MemoryInfo()
	if mem.TotalBytes == 0 {
		cases = append(cases, Case{Name: "内存水位可读", OK: false, Detail: "读不到 /proc/meminfo"})
	} else {
		cases = append(cases, Case{
			Name:   "内存水位安全",
			OK:     mem.UsedPct < memWarnPct,
			Detail: formatPct("内存", mem.UsedPct, memWarnPct),
		})
	}

	// 3. SSH 存活（ssh.service 或 sshd.service，任一 active 即可）
	sshState := "unknown"
	sshActive := false
	for _, unit := range []string{"sshd.service", "ssh.service"} {
		active, judgeable := b.unitActive(ctx, "system", unit)
		if !judgeable {
			sshState = "unjudgeable"
			break
		}
		sshState = "judged"
		if active {
			sshActive = true
			break
		}
	}
	switch sshState {
	case "unjudgeable":
		cases = append(cases, Case{Name: "SSH 服务存活", OK: false, Detail: "跳过：本机没有 systemctl，无法判定"})
	default:
		detail := "sshd/ssh 未运行"
		if sshActive {
			detail = "sshd/ssh 运行中"
		}
		cases = append(cases, Case{Name: "SSH 服务存活", OK: sshActive, Detail: detail})
	}

	// 4. 容器运行时存活（没装 docker 就跳过，不算失败）
	if _, err := exec.LookPath("docker"); err != nil {
		cases = append(cases, Case{Name: "容器运行时存活", OK: false, Detail: "跳过：本机未安装 docker"})
	} else if active, judgeable := b.unitActive(ctx, "system", "docker.service"); !judgeable {
		cases = append(cases, Case{Name: "容器运行时存活", OK: false, Detail: "跳过：无法判定 docker 单元状态"})
	} else {
		cases = append(cases, Case{
			Name:   "容器运行时存活",
			OK:     active,
			Detail: map[bool]string{true: "docker.service 运行中", false: "docker.service 未运行"}[active],
		})
	}

	res := Result{RanAt: b.now().Format(time.RFC3339), Available: true, Cases: cases}
	for _, c := range cases {
		// 「跳过」用 detail 前缀标记（注意中文按字节取前缀会切坏 UTF-8，用 HasPrefix）
		if strings.HasPrefix(c.Detail, "跳过") {
			res.Skipped++
			continue
		}
		if c.OK {
			res.Passed++
		} else {
			res.Failed++
		}
	}
	if len(cases) > 0 && res.Passed == 0 && res.Failed == 0 {
		res.Available = false
		res.Reason = "内置自检无法判定本机状态（缺少 /proc 与 systemctl）"
	}
	return res
}

func formatPct(label string, used, limit float64) string {
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }
	return label + " 已用 " + f(used) + "%，阈值 " + f(limit) + "%"
}
