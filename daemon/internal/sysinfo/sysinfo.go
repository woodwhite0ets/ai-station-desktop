// Package sysinfo 采集硬件水位（CPU / 内存 / 磁盘），全部来自 /proc 与 statfs，
// 不依赖 root，也不执行任何外部命令。
package sysinfo

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CPU 是 /api/overview 的 cpu 字段。
type CPU struct {
	Model    string  `json:"model"`
	Cores    int     `json:"cores"`
	Load1    float64 `json:"load1"`
	UsagePct float64 `json:"usagePct"`
}

// Memory 是 /api/overview 的 memory 字段。
type Memory struct {
	TotalBytes uint64  `json:"totalBytes"`
	UsedBytes  uint64  `json:"usedBytes"`
	UsedPct    float64 `json:"usedPct"`
}

// Disk 是 /api/overview 的 disks 元素。
type Disk struct {
	Mount      string  `json:"mount"`
	TotalBytes uint64  `json:"totalBytes"`
	UsedBytes  uint64  `json:"usedBytes"`
	UsedPct    float64 `json:"usedPct"`
}

// UptimeSec 返回系统开机秒数。
func UptimeSec() uint64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	f, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || f < 0 {
		return 0
	}
	return uint64(f)
}

// Hostname 返回主机名。
func Hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}

// cpuTimes 是从 /proc/stat 第一行解析出的时间片。
type cpuTimes struct {
	total uint64
	idle  uint64
}

func readCPUTimes(path string) (cpuTimes, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return cpuTimes{}, err
	}
	return parseCPUTimes(string(b))
}

// parseCPUTimes 解析 `cpu  user nice system idle iowait irq softirq steal ...`。
func parseCPUTimes(content string) (cpuTimes, error) {
	line, _, _ := strings.Cut(content, "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTimes{}, errInvalid
	}
	var ct cpuTimes
	for i, raw := range fields[1:] {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return cpuTimes{}, errInvalid
		}
		ct.total += v
		if i == 3 || i == 4 { // idle + iowait
			ct.idle += v
		}
	}
	return ct, nil
}

type simpleError string

func (e simpleError) Error() string { return string(e) }

const errInvalid = simpleError("malformed /proc data")

// usage 由两个时间片采样算出 0-100 的占用率；除数无效时返回 0。
func usage(prev, cur cpuTimes) float64 {
	totalDelta := float64(cur.total - prev.total)
	idleDelta := float64(cur.idle - prev.idle)
	if totalDelta <= 0 || idleDelta > totalDelta {
		return 0
	}
	return round1((totalDelta - idleDelta) / totalDelta * 100)
}

func round1(v float64) float64 {
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return float64(int64(v*10+0.5)) / 10
}

// Sampler 在后台每 2 秒采样一次 CPU，handler 读取最新值，避免每次请求阻塞。
type Sampler struct {
	mu   sync.RWMutex
	cur  cpuTimes
	prev cpuTimes
	path string

	stop chan struct{}
	once sync.Once
}

// NewSampler 创建一个后台采样器，需调用 Start；Stop 释放。
func NewSampler() *Sampler {
	s := &Sampler{path: "/proc/stat", stop: make(chan struct{})}
	if cur, err := readCPUTimes(s.path); err == nil {
		s.prev = cur
		s.cur = cur
	}
	return s
}

// Start 启动后台采样（幂等）。
func (s *Sampler) Start() {
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				s.sample()
			}
		}
	}()
}

// Stop 停止后台采样。
func (s *Sampler) Stop() { s.once.Do(func() { close(s.stop) }) }

func (s *Sampler) sample() {
	cur, err := readCPUTimes(s.path)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.prev, s.cur = s.cur, cur
	s.mu.Unlock()
}

// UsagePct 返回最近一次采样的 CPU 占用率。
func (s *Sampler) UsagePct() float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return usage(s.prev, s.cur)
}

// CPUInfo 读取 /proc/cpuinfo 的型号与逻辑核数，另读 loadavg。
func CPUInfo(s *Sampler) CPU {
	model, cores := procCPUInfo("/proc/cpuinfo")
	return CPU{
		Model:    model,
		Cores:    cores,
		Load1:    Load1("/proc/loadavg"),
		UsagePct: s.UsagePct(),
	}
}

func procCPUInfo(path string) (string, int) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "unknown", 0
	}
	return parseCPUInfo(string(b))
}

func parseCPUInfo(content string) (string, int) {
	model := ""
	cores := 0
	for _, line := range strings.Split(content, "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		switch key {
		case "processor":
			cores++
		case "model name", "Model", "cpu model":
			if model == "" {
				model = val
			}
		}
	}
	if model == "" {
		model = "unknown"
	}
	return model, cores
}

// Load1 读取 1 分钟平均负载。
func Load1(path string) float64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	f, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return f
}

// MemoryInfo 解析 /proc/meminfo 得到总量与已用（total - available）。
func MemoryInfo() Memory {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return Memory{}
	}
	return parseMeminfo(string(b))
}

func parseMeminfo(content string) Memory {
	vals := map[string]uint64{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := sc.Text()
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		vals[strings.TrimSpace(key)] = v * 1024 // kB -> bytes
	}
	total := vals["MemTotal"]
	if total == 0 {
		return Memory{}
	}
	avail := vals["MemAvailable"]
	if avail == 0 {
		// 老内核无 MemAvailable：用 free + buffers + cache 近似。
		avail = vals["MemFree"] + vals["Buffers"] + vals["Cached"]
	}
	if avail > total {
		avail = total
	}
	used := total - avail
	return Memory{TotalBytes: total, UsedBytes: used, UsedPct: round1(float64(used) / float64(total) * 100)}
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
		var st syscall.Statfs_t
		if err := syscall.Statfs(m, &st); err != nil {
			continue
		}
		bsize := uint64(st.Bsize)
		total := st.Blocks * bsize
		free := st.Bavail * bsize
		if total == 0 || free > total {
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

// mountedPaths 解析 /proc/mounts，得到真实挂载点集合。
func mountedPaths(path string) map[string]bool {
	out := map[string]bool{"/": true}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		// /proc/mounts 用 \040 转义空格。
		out[strings.ReplaceAll(fields[1], `\040`, " ")] = true
	}
	return out
}
