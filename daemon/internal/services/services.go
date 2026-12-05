// Package services 读取服务清单 JSON，并做只读探活。
//
// 安全边界：清单里的 `probe` 是 shell 字符串（历史遗留），本包**绝不执行**它；
// 探活只用两种确定性手段：
//  1. systemd 单元状态（systemctl is-active，参数固定、无 shell）
//  2. 对 ports[].port 做本地 TCP 连接探测（127.0.0.1，短超时）
package services

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Item 对应 /api/services 的 items 元素（字段名与 API 契约一致）。
type Item struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Unit    string `json:"unit"`
	Active  bool   `json:"active"`
	ProbeOk bool   `json:"probeOk"`
	Ports   []int  `json:"ports"`
	Desc    string `json:"desc"`
}

// Response 是 GET /api/services 的响应体。
// Error 只在「探活能力本身缺失」时出现（如没有 systemd），此时 Items 仍返回。
type Response struct {
	Items []Item `json:"items"`
	Error string `json:"error,omitempty"`
}

// rawItem 是清单文件的宽松形态：ports 既可能是数字也可能是 {port,bind}。
type rawItem struct {
	ID    string            `json:"id"`
	Kind  string            `json:"kind"`
	Unit  string            `json:"unit"`
	Ports []json.RawMessage `json:"ports"`
	Desc  string            `json:"desc"`
}

type rawFile struct {
	Services []rawItem `json:"services"`
}

// parsePort 解析 `22` 与 `{"port":22,"bind":"lan"}` 两种写法。
func parsePort(raw json.RawMessage) (int, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0, false
	}
	if raw[0] == '{' {
		var obj struct {
			Port int `json:"port"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return 0, false
		}
		return obj.Port, obj.Port > 0
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, false
	}
	return n, n > 0
}

// ParseInventory 解析清单文件内容；同时接受 {"services":[...]} 与裸数组。
func ParseInventory(b []byte) ([]rawItem, error) {
	if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '[' {
		var arr []rawItem
		if err := json.Unmarshal(t, &arr); err != nil {
			return nil, fmt.Errorf("解析服务清单失败: %w", err)
		}
		return arr, nil
	}
	var f rawFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("解析服务清单失败: %w", err)
	}
	return f.Services, nil
}

// Runner 抽象外部只读命令，便于单测注入。
type Runner interface {
	UnitActive(kind, unit string) bool
}

// ExecRunner 用 systemctl 查单元状态。
type ExecRunner struct {
	Timeout time.Duration
	// SystemctlPath 允许测试替换；默认 "systemctl"。
	SystemctlPath string
}

// Available 报告探活命令是否存在：没有 systemd 的机器上要如实说明，
// 否则所有服务都会显示 inactive，看起来像「全都挂了」。
func (r ExecRunner) Available() bool {
	bin := r.SystemctlPath
	if bin == "" {
		bin = "systemctl"
	}
	_, err := exec.LookPath(bin)
	return err == nil
}

// UnitActive 返回单元是否 active；unknown 单元或命令缺失一律 false。
func (r ExecRunner) UnitActive(kind, unit string) bool {
	if unit == "" {
		return false
	}
	bin := r.SystemctlPath
	if bin == "" {
		bin = "systemctl"
	}
	args := []string{"is-active", "--quiet", unit}
	if kind == "user" {
		args = []string{"--user", "is-active", "--quiet", unit}
	}
	ctxTimeout := r.Timeout
	if ctxTimeout <= 0 {
		ctxTimeout = 3 * time.Second
	}
	done := make(chan error, 1)
	cmd := exec.Command(bin, args...)
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err == nil
	case <-time.After(ctxTimeout):
		_ = cmd.Process.Kill()
		<-done
		return false
	}
}

// Load 读取清单路径并探活；文件缺失时返回空列表而非报错（后端降级不影响 UI）。
type Loader struct {
	Path         string
	Runner       Runner
	ProbeTimeout time.Duration
	CacheTTL     time.Duration

	mu       sync.Mutex
	cached   Response
	cachedAt time.Time
}

// Get 返回（可能命中的）探活结果。
func (l *Loader) Get() Response {
	ttl := l.CacheTTL
	if ttl <= 0 {
		ttl = 3 * time.Second
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.cachedAt) < ttl {
		return l.cached
	}
	resp := l.probe()
	l.cached, l.cachedAt = resp, time.Now()
	return resp
}

func (l *Loader) probe() Response {
	if strings.TrimSpace(l.Path) == "" {
		return Response{Items: []Item{}, Error: "未配置服务清单（config.servicesPath），本机没有可展示的服务"}
	}
	b, err := os.ReadFile(l.Path)
	if err != nil {
		// 路径配了但读不到：说清是哪个文件，别让使用者去猜。
		return Response{Items: []Item{}, Error: "服务清单读不到：" + l.Path}
	}
	raws, err := ParseInventory(b)
	if err != nil {
		return Response{Items: []Item{}, Error: err.Error()}
	}
	items := make([]Item, len(raws))
	var wg sync.WaitGroup
	for i, r := range raws {
		wg.Add(1)
		go func(i int, r rawItem) {
			defer wg.Done()
			ports := make([]int, 0, len(r.Ports))
			for _, p := range r.Ports {
				if n, ok := parsePort(p); ok {
					ports = append(ports, n)
				}
			}
			active := false
			if l.Runner != nil {
				active = l.Runner.UnitActive(r.Kind, r.Unit)
			}
			probeOK := probePorts(ports, l.probeTimeout())
			if len(ports) == 0 {
				// UDP-only 或 oneshot 服务没有可拨的 TCP 端口，
				// 用单元状态作为代理信号，避免永远显示黄灯。
				probeOK = active
			}
			items[i] = Item{
				ID:      r.ID,
				Kind:    r.Kind,
				Unit:    r.Unit,
				Active:  active,
				ProbeOk: probeOK,
				Ports:   ports,
				Desc:    r.Desc,
			}
		}(i, r)
	}
	wg.Wait()
	resp := Response{Items: items}
	if av, ok := l.Runner.(interface{ Available() bool }); ok && !av.Available() {
		hasUnits := false
		for _, it := range items {
			if it.Unit != "" {
				hasUnits = true
				break
			}
		}
		if hasUnits {
			resp.Error = "未检测到 systemd（systemctl）：服务状态无法判定，已按 inactive 展示"
		}
	}
	return resp
}

func (l *Loader) probeTimeout() time.Duration {
	if l.ProbeTimeout > 0 {
		return l.ProbeTimeout
	}
	return 700 * time.Millisecond
}

// probePorts 只要有任一端口可连即视为探测成功；无端口时返回 false（由 active 表达）。
func probePorts(ports []int, timeout time.Duration) bool {
	for _, p := range ports {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p))
		conn, err := net.DialTimeout("tcp", addr, timeout)
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

// Healthy 统计总数与健康数（单元 active 且端口探测通过）。
func Healthy(resp Response) (total, healthy int) {
	for _, it := range resp.Items {
		total++
		if it.Active && it.ProbeOk {
			healthy++
		}
	}
	return total, healthy
}
