package sysinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseCPUTimes(t *testing.T) {
	ct, err := parseCPUTimes("cpu  100 0 50 1000 10 0 0 0 0 0\ncpu0 1 2 3 4\n")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if ct.total != 1160 || ct.idle != 1010 {
		t.Fatalf("total=%d idle=%d，期望 1160/1010", ct.total, ct.idle)
	}

	if _, err := parseCPUTimes("intr 1 2 3\n"); err == nil {
		t.Fatal("非法内容应当报错")
	}
}

func TestUsage(t *testing.T) {
	prev := cpuTimes{total: 1000, idle: 800}
	cur := cpuTimes{total: 1200, idle: 900}
	// 200 tick 中 100 忙 -> 50%
	if got := usage(prev, cur); got != 50.0 {
		t.Fatalf("usage=%v，期望 50", got)
	}
	// 除数为 0 时安全返回 0
	if got := usage(cur, cur); got != 0 {
		t.Fatalf("无增量时应为 0，得到 %v", got)
	}
}

func TestParseMeminfo(t *testing.T) {
	content := `MemTotal:       16384000 kB
MemFree:         1000000 kB
MemAvailable:    8192000 kB
Buffers:          100000 kB
Cached:          2000000 kB
`
	m := parseMeminfo(content)
	if m.TotalBytes != 16384000*1024 {
		t.Fatalf("总量解析错误: %d", m.TotalBytes)
	}
	if m.UsedBytes != (16384000-8192000)*1024 {
		t.Fatalf("已用解析错误: %d", m.UsedBytes)
	}
	if m.UsedPct != 50.0 {
		t.Fatalf("占比错误: %v", m.UsedPct)
	}
}

func TestParseMeminfoFallbackWithoutAvailable(t *testing.T) {
	content := `MemTotal:  1000 kB
MemFree:    100 kB
Buffers:    100 kB
Cached:     300 kB
`
	m := parseMeminfo(content)
	if m.UsedBytes != 500*1024 {
		t.Fatalf("老内核回退计算错误: %d", m.UsedBytes)
	}
}

func TestParseCPUInfo(t *testing.T) {
	content := `processor	: 0
model name	: Intel(R) Xeon(R) CPU E5-2673 v3 @ 2.40GHz
processor	: 1
model name	: Intel(R) Xeon(R) CPU E5-2673 v3 @ 2.40GHz
`
	model, cores := parseCPUInfo(content)
	if cores != 2 {
		t.Fatalf("核数=%d，期望 2", cores)
	}
	if model == "" || model == "unknown" {
		t.Fatalf("型号解析失败: %q", model)
	}
}

func TestParseCPUInfoARM(t *testing.T) {
	// ARM 常见的两种写法：Processor / Hardware（没有 model name）
	cases := []struct {
		content string
		cores   int
	}{
		{"processor\t: 0\nProcessor\t: ARMv8 Processor rev 1 (v8l)\nprocessor\t: 1\nProcessor\t: ARMv8 Processor rev 1 (v8l)\n", 2},
		{"processor\t: 0\nmodel name\t: Cortex-A76\nHardware\t: BCM2711\n", 1},
	}
	for _, c := range cases {
		model, cores := parseCPUInfo(c.content)
		if model == "unknown" || model == "" {
			t.Fatalf("ARM 型号解析失败: %q", model)
		}
		if cores != c.cores {
			t.Fatalf("核数=%d，期望 %d", cores, c.cores)
		}
	}
}

func TestLoad1AndUptime(t *testing.T) {
	dir := t.TempDir()
	load := filepath.Join(dir, "loadavg")
	if err := os.WriteFile(load, []byte("0.23 0.30 0.35 1/100 12345\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Load1(load); got != 0.23 {
		t.Fatalf("load1=%v，期望 0.23", got)
	}
	if got := Load1(filepath.Join(dir, "missing")); got != 0 {
		t.Fatalf("缺失文件应返回 0，得到 %v", got)
	}

	if got := UptimeSec(); got == 0 {
		t.Skip("/proc/uptime 不可读，跳过")
	}
}

func TestDisksSkipsUnknownMounts(t *testing.T) {
	disks := Disks([]string{"/", "/definitely/not/a/mount", ""})
	if len(disks) != 1 {
		t.Fatalf("期望只有根挂载点，得到 %d 个: %+v", len(disks), disks)
	}
	if disks[0].Mount != "/" || disks[0].TotalBytes == 0 {
		t.Fatalf("根目录水位异常: %+v", disks[0])
	}
	if disks[0].UsedPct < 0 || disks[0].UsedPct > 100 {
		t.Fatalf("占比越界: %v", disks[0].UsedPct)
	}
}

func TestSamplerUsageIsBounded(t *testing.T) {
	s := NewSampler()
	defer s.Stop()
	if pct := s.UsagePct(); pct < 0 || pct > 100 {
		t.Fatalf("占用率越界: %v", pct)
	}
}
