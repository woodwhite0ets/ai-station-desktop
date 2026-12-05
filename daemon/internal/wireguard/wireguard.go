// Package wireguard 解析 `wg show <if> dump`，只暴露契约允许的字段。
//
// 隐私红线：dump 的第一行含接口私钥，本包解析后**立即丢弃**，
// 结构体里没有私钥字段，序列化路径上不可能泄漏。
package wireguard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Peer 对应 /api/wireguard 的 peers 元素。
type Peer struct {
	Name               string `json:"name"`
	AllowedIP          string `json:"allowedIp"`
	Endpoint           string `json:"endpoint"`
	LatestHandshakeSec int64  `json:"latestHandshakeSec"`
	RxBytes            int64  `json:"rxBytes"`
	TxBytes            int64  `json:"txBytes"`
	Online             bool   `json:"online"`
}

// Status 是 GET /api/wireguard 的响应体。
// 契约 §7：组件缺失/无权限时返回 200 + available:false + reason，绝不 5xx。
type Status struct {
	Interface  string `json:"interface"`
	ListenPort int    `json:"listenPort"`
	Peers      []Peer `json:"peers"`
	Available  bool   `json:"available"`
	Reason     string `json:"reason,omitempty"`
}

// OnlineWindowSec：最近一次握手在此窗口内视为在线。
const OnlineWindowSec int64 = 180

// Dumper 抽象命令执行，便于单测注入。
type Dumper interface {
	Dump(iface string) ([]byte, error)
}

// ExecDumper 调用 wg（只读，参数固定）。
type ExecDumper struct {
	Path    string
	Timeout time.Duration
}

// Dump 执行 `wg show <iface> dump`；stderr 一并带回，便于给出可读错误。
func (d ExecDumper) Dump(iface string) ([]byte, error) {
	bin := d.Path
	if bin == "" {
		bin = "wg"
	}
	to := d.Timeout
	if to <= 0 {
		to = 3 * time.Second
	}

	cmd := exec.Command(bin, "show", iface, "dump")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return nil, fmt.Errorf("%w: %s", err, msg)
			}
			return nil, err
		}
		return stdout.Bytes(), nil
	case <-time.After(to):
		_ = cmd.Process.Kill()
		<-done
		return nil, fmt.Errorf("wg show 超时")
	}
}

// Reader 组合 dump 与可选的公钥→设备名映射。
type Reader struct {
	Iface   string
	Dumper  Dumper
	Names   map[string]string // 公钥 -> 展示名（来自 WG_PEER_NAMES）
	Now     func() time.Time
	LastErr string
}

// NamesFromEnv 解析 WG_PEER_NAMES（JSON: {"<pubkey>":"ipad"}）。
func NamesFromEnv(raw string) map[string]string {
	out := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[string]string{}
	}
	return out
}

// Get 返回当前状态；wg 不可用（无权限/未安装/无接口）时返回带 error 的空结果。
func (r *Reader) Get() Status {
	iface := r.Iface
	if iface == "" {
		iface = "wg0"
	}
	st := Status{Interface: iface, Peers: []Peer{}, Available: true}
	if r.Dumper == nil {
		st.Available = false
		st.Reason = "wg 探针未配置"
		return st
	}
	out, err := r.Dumper.Dump(iface)
	if err != nil {
		st.Available = false
		st.Reason = normalizeErr(err)
		return st
	}
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	return ParseDump(iface, string(out), r.Names, now)
}

func normalizeErr(err error) string {
	msg := err.Error()
	if strings.Contains(msg, "executable file not found") || strings.Contains(msg, "no such file or directory") {
		return "未安装 wg（WireGuard 工具）或不在 PATH 中"
	}
	if strings.Contains(msg, "Operation not permitted") || strings.Contains(msg, "permission denied") {
		return "无权读取 wg 状态（守护进程需要 root 或 CAP_NET_ADMIN）"
	}
	if strings.Contains(msg, "No such device") || strings.Contains(msg, "Unable to access interface") {
		return "接口不存在或未被允许访问"
	}
	return "wg 状态不可读"
}

// ParseDump 把 `wg show dump` 输出转成契约结构。样例（制表符分隔）：
//
//	<privkey> <pubkey> <listenPort> <fwmark>
//	<pubkey> <psk> <endpoint> <allowed-ips> <latest-handshake> <rx> <tx> <keepalive>
func ParseDump(iface, dump string, names map[string]string, now time.Time) Status {
	st := Status{Interface: iface, Peers: []Peer{}, Available: true}
	lines := strings.Split(strings.TrimRight(dump, "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return st
	}
	ifaceFields := strings.Split(lines[0], "\t")
	if len(ifaceFields) >= 3 {
		// ifaceFields[0] 是私钥，刻意不读取、不保留。
		if p, err := strconv.Atoi(strings.TrimSpace(ifaceFields[2])); err == nil {
			st.ListenPort = p
		}
	}
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 8 {
			continue
		}
		peer := Peer{AllowedIP: firstAllowed(f[3]), Endpoint: f[2]}
		if peer.Endpoint == "(none)" {
			peer.Endpoint = ""
		}
		handshake, _ := strconv.ParseInt(strings.TrimSpace(f[4]), 10, 64)
		peer.RxBytes, _ = strconv.ParseInt(strings.TrimSpace(f[5]), 10, 64)
		peer.TxBytes, _ = strconv.ParseInt(strings.TrimSpace(f[6]), 10, 64)
		if handshake > 0 {
			sec := now.Unix() - handshake
			if sec < 0 {
				sec = 0
			}
			peer.LatestHandshakeSec = sec
			peer.Online = sec <= OnlineWindowSec
		}
		peer.Name = peerName(f[0], names)
		st.Peers = append(st.Peers, peer)
	}
	return st
}

func firstAllowed(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, ','); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// peerName 优先用用户配置的映射，否则用公钥短前缀兜底。
func peerName(pubkey string, names map[string]string) string {
	if pubkey == "" {
		return "unknown"
	}
	if n, ok := names[pubkey]; ok && strings.TrimSpace(n) != "" {
		return n
	}
	short := pubkey
	if len(short) > 8 {
		short = short[:8]
	}
	return "peer-" + short
}
