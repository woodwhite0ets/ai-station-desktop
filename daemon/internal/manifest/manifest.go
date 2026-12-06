// Package manifest 读写「服务清单」：GET / PUT /api/manifest 的模型、校验与原子落盘。
//
// 安全边界：清单里只允许 http / tcp 两类探针；出现 cmd 或任何其它类型一律拒绝，
// 本包不执行任何命令（探针执行见 internal/probe，只发 HTTP 请求或做 TCP 连接）。
//
// 形状只有一份真源：条目就是 id / kind / unit / ports / desc / probe 六个字段，
// 与 config/services.example.json、/api/services 暴露给桌面端的形状完全一致。
// ports 保留两种写法（22 与 {"port":22,"bind":"lan"}），写回时原样保留 bind。
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"ai-station-desktop/daemon/internal/fsutil"
)

// Source 取值：file（读到了清单文件）/ discovered（没有可读清单，用自动发现兜底）。
const (
	SourceFile       = "file"
	SourceDiscovered = "discovered"
)

// 清单上限与字段长度上限（契约 §9，改这里就要同步改 docs/API-CONTRACT.md）。
const (
	MaxServices     = 200
	MaxDescLen      = 80
	MaxUnitLen      = 200
	MaxPorts        = 8
	MaxBodyContains = 200
	DefaultTimeoutM = 2000
	MinTimeoutM     = 500
	MaxTimeoutM     = 10000
)

// Expect 是 http 探针的期望值；全部可选，缺省只看「能连上并返回」。
type Expect struct {
	Status       int    `json:"status,omitempty"`
	BodyContains string `json:"bodyContains,omitempty"`
	MaxMs        int    `json:"maxMs,omitempty"`
}

// Probe 是一条自定义探针。Type 只有 http / tcp 两种。
type Probe struct {
	Type      string  `json:"type"`
	URL       string  `json:"url,omitempty"`
	HostPort  string  `json:"hostPort,omitempty"`
	Expect    *Expect `json:"expect,omitempty"`
	TimeoutMs int     `json:"timeoutMs,omitempty"`
}

// UnmarshalJSON 宽容历史形态：probe 不是对象时（旧清单里留的是 shell 字符串）
// 一律读成一个空探针，不报错；normalize 会把「type 不是 http/tcp」的探针清成
// nil（读侧一律宽容），保存时自然被清除。对象形态照常严格解析。
func (p *Probe) UnmarshalJSON(b []byte) error {
	t := bytes.TrimSpace(b)
	if len(t) == 0 || t[0] != '{' {
		return nil
	}
	type plain Probe // 去掉方法，避免递归
	var v plain
	if err := json.Unmarshal(t, &v); err != nil {
		return err
	}
	*p = Probe(v)
	return nil
}

// TimeoutMsOrDefault 返回生效的超时（毫秒），缺省 2000。
func (p Probe) TimeoutMsOrDefault() int {
	if p.TimeoutMs > 0 {
		return p.TimeoutMs
	}
	return DefaultTimeoutM
}

// Service 是清单里的一条服务，六个字段与契约完全一致，没有兼容字段。
type Service struct {
	ID    string            `json:"id"`
	Kind  string            `json:"kind"`
	Unit  string            `json:"unit"`
	Ports []json.RawMessage `json:"ports"`
	Desc  string            `json:"desc"`
	Probe *Probe            `json:"probe,omitempty"`
}

// PortInts 返回条目声明的 TCP 端口（解析失败的元素在校验阶段就会被拒）。
func (s Service) PortInts() []int {
	out := make([]int, 0, len(s.Ports))
	for _, raw := range s.Ports {
		if n, _, ok := parsePortEntry(raw); ok {
			out = append(out, n)
		}
	}
	return out
}

// PortsFromInts 把端口号转成清单里的裸整数写法，供自动发现结果转条目时使用。
func PortsFromInts(ports []int) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(ports))
	for _, p := range ports {
		out = append(out, json.RawMessage(strconv.Itoa(p)))
	}
	return out
}

// File 是清单文件的模型，也是 GET /api/manifest 的响应体。
type File struct {
	Source   string    `json:"source"`
	Path     string    `json:"path"`
	ReadOnly bool      `json:"readOnly"`
	Services []Service `json:"services"`
}

// Request 是 PUT /api/manifest 的请求体（只认 services）。
type Request struct {
	Services []Service `json:"services"`
}

// Result 是 PUT 成功后的回执。
type Result struct {
	Path   string
	Count  int
	Backup string
}

// ValidationError 带 JSONPath 风格的字段位置，前端直接标在对应输入框上。
type ValidationError struct {
	Message string
	Field   string
}

func (e *ValidationError) Error() string { return e.Message }

func invalid(field, format string, args ...any) *ValidationError {
	return &ValidationError{Message: fmt.Sprintf(format, args...), Field: field}
}

// doc 是磁盘上的完整文件结构；_comment 只有旧模板里才有，写回时保留。
type doc struct {
	Comment  string    `json:"_comment,omitempty"`
	Services []Service `json:"services"`
}

// Parse 解析磁盘上的清单内容：同时接受 {"services":[...]} 与裸数组两种形态。
func Parse(b []byte) ([]Service, error) {
	t := bytes.TrimSpace(b)
	if len(t) > 0 && t[0] == '[' {
		var arr []Service
		if err := json.Unmarshal(t, &arr); err != nil {
			return nil, fmt.Errorf("清单不是合法 JSON：%w", err)
		}
		return normalize(arr), nil
	}
	var d doc
	if err := json.Unmarshal(t, &d); err != nil {
		return nil, fmt.Errorf("清单不是合法 JSON：%w", err)
	}
	return normalize(d.Services), nil
}

// normalize 只做两件事：ports 缺省补成空数组（不返回 null），
// 以及把「type 不是 http/tcp」的 probe 清成 nil。
//
// 读侧一律宽容：历史字符串形态、{"cmd": "…"} 对象形态都读作无探针，
// 不报错、不执行、不影响其它条目；写侧（Validate）照样严格，
// 显式 PUT {"type": "cmd"} 仍然 400。
func normalize(svcs []Service) []Service {
	out := make([]Service, len(svcs))
	for i, s := range svcs {
		if s.Ports == nil {
			s.Ports = []json.RawMessage{}
		}
		if s.Probe != nil && s.Probe.Type != "http" && s.Probe.Type != "tcp" {
			s.Probe = nil
		}
		out[i] = s
	}
	return out
}

// Store 绑定生效中的清单路径（配置了 servicesPath 就用它，否则用默认路径）。
type Store struct {
	Path string
}

// Read 读清单；文件不存在时返回 source=discovered 与空列表，由调用方用自动发现兜底。
func (s *Store) Read() (File, error) {
	f := File{Path: s.Path, ReadOnly: s.readOnly(), Services: []Service{}}
	if strings.TrimSpace(s.Path) == "" {
		f.Source = SourceDiscovered
		return f, nil
	}
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		f.Source = SourceDiscovered
		return f, nil
	}
	if err != nil {
		return f, fmt.Errorf("服务清单读不到：%s", s.Path)
	}
	svcs, err := Parse(b)
	if err != nil {
		return f, fmt.Errorf("%s：%s", err.Error(), s.Path)
	}
	f.Source = SourceFile
	f.Services = svcs
	return f, nil
}

// Write 校验请求体后原子写盘：先备份旧文件（只留一份 .bak），再临时文件 + fsync + rename。
func (s *Store) Write(raw []byte) (Result, error) {
	if strings.TrimSpace(s.Path) == "" {
		return Result{}, errors.New("没有可写的清单路径：请先在配置里填 servicesPath")
	}
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return Result{}, &ValidationError{Message: "请求体不是合法 JSON：" + err.Error()}
	}
	if err := Validate(req.Services); err != nil {
		return Result{}, err
	}

	payload, err := marshalDoc(s.existingComment(), normalize(req.Services))
	if err != nil {
		return Result{}, err
	}
	mode, ok := fileMode(s.Path)
	if !ok {
		mode = 0o600 // 新文件：清单里可能有内网地址，默认只给属主读写
	}
	backup, err := s.backup(mode)
	if err != nil {
		return Result{}, err
	}
	if err := fsutil.WriteAtomically(s.Path, payload, mode); err != nil {
		return Result{}, fmt.Errorf("写入清单失败：%w", err)
	}
	return Result{Path: s.Path, Count: len(req.Services), Backup: backup}, nil
}

// existingComment 保留旧文件里的 _comment（模板说明），读不到就当没有。
func (s *Store) existingComment() string {
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return ""
	}
	var d doc
	if json.Unmarshal(b, &d) != nil {
		return ""
	}
	return d.Comment
}

// backup 把旧文件复制成 <path>.bak（只保留一份，覆盖旧的备份），沿用原文件模式位。
func (s *Store) backup(mode os.FileMode) (string, error) {
	old, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取旧清单失败：%w", err)
	}
	bak := s.Path + ".bak"
	if err := fsutil.WriteAtomically(bak, old, mode); err != nil {
		return "", fmt.Errorf("备份旧清单失败：%w", err)
	}
	return bak, nil
}

// fileMode 取目标文件现在的权限位；文件还不存在时返回 ok=false。
func fileMode(path string) (os.FileMode, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	return fi.Mode().Perm(), true
}

// readOnly 报告目标位置现在是否可写：探一下属主目录能不能创建文件。
func (s *Store) readOnly() bool {
	if strings.TrimSpace(s.Path) == "" {
		return false
	}
	dir := filepath.Dir(s.Path)
	for {
		if fi, err := os.Stat(dir); err == nil {
			if !fi.IsDir() {
				return true
			}
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
		dir = parent
	}
	f, err := os.CreateTemp(dir, ".probe-writable-*")
	if err != nil {
		return true
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return false
}

func marshalDoc(comment string, services []Service) ([]byte, error) {
	if services == nil {
		services = []Service{}
	}
	pretty, err := json.MarshalIndent(doc{Comment: comment, Services: services}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(pretty, '\n'), nil
}

// ---------- 校验 ----------

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

var allowedKinds = map[string]bool{"system": true, "user": true, "docker": true, "cmd": true}

// allowedBinds 是 ports[].bind 的取值：声明这个端口对谁可见。
var allowedBinds = map[string]bool{"lan": true, "local": true, "public": true}

// Validate 逐条校验清单；返回的第一个错误带字段位置。
//
// 规则与 docs/API-CONTRACT.md §9 一一对应，改规则要同时改契约和测试。
func Validate(services []Service) error {
	if len(services) == 0 {
		return invalid("services", "服务清单不能为空，至少要有一条")
	}
	if len(services) > MaxServices {
		return invalid("services", "服务清单最多 %d 条（当前 %d 条）", MaxServices, len(services))
	}

	seen := map[string]int{}
	for i, s := range services {
		at := fmt.Sprintf("services[%d]", i)
		no := i + 1

		if s.ID == "" {
			return invalid(at+".id", "第 %d 条缺少 id", no)
		}
		if !idPattern.MatchString(s.ID) {
			return invalid(at+".id",
				"第 %d 条的 id「%s」不合法：只能用小写字母、数字和 . _ -，且不超过 64 个字符", no, s.ID)
		}
		if prev, dup := seen[s.ID]; dup {
			return invalid(at+".id", "第 %d 条的服务 id 重复：%s（与第 %d 条相同）", no, s.ID, prev+1)
		}
		seen[s.ID] = i

		if !allowedKinds[s.Kind] {
			return invalid(at+".kind",
				"第 %d 条的 kind「%s」不支持：只允许 system / user / docker / cmd", no, s.Kind)
		}
		if s.Unit == "" {
			return invalid(at+".unit", "第 %d 条缺少 unit（kind=docker 时填容器名）", no)
		}
		if len([]rune(s.Unit)) > MaxUnitLen {
			return invalid(at+".unit", "第 %d 条的 unit 太长（%d 字符，上限 %d）", no, len([]rune(s.Unit)), MaxUnitLen)
		}
		if len([]rune(s.Desc)) > MaxDescLen {
			return invalid(at+".desc", "第 %d 条的 desc 太长（%d 字符，上限 %d）", no, len([]rune(s.Desc)), MaxDescLen)
		}
		if len(s.Ports) > MaxPorts {
			return invalid(at+".ports", "第 %d 条的 ports 最多 %d 个（当前 %d 个）", no, MaxPorts, len(s.Ports))
		}
		for j, raw := range s.Ports {
			if _, bind, ok := parsePortEntry(raw); !ok {
				return invalid(fmt.Sprintf("%s.ports[%d]", at, j),
					"第 %d 条清单里第 %d 个端口不是合法端口（1-65535 的整数，或 {\"port\":…,\"bind\":\"lan|local|public\"} 对象）", no, j+1)
			} else if bind != "" && !allowedBinds[bind] {
				return invalid(fmt.Sprintf("%s.ports[%d].bind", at, j),
					"第 %d 条清单里第 %d 个端口的 bind「%s」不支持：只允许 lan / local / public", no, j+1, bind)
			}
		}
		if err := validateProbe(at, no, s.Probe); err != nil {
			return err
		}
	}
	return nil
}

func validateProbe(at string, no int, p *Probe) error {
	if p == nil {
		return nil
	}
	switch p.Type {
	case "http", "tcp":
	default:
		return invalid(at+".probe.type",
			"第 %d 条的 probe.type「%s」不支持：只允许 http 与 tcp（daemon 不执行任何命令）", no, p.Type)
	}

	if p.TimeoutMs != 0 && (p.TimeoutMs < MinTimeoutM || p.TimeoutMs > MaxTimeoutM) {
		return invalid(at+".probe.timeoutMs", "第 %d 条的 probe.timeoutMs %d 超出范围（%d-%d 毫秒）",
			no, p.TimeoutMs, MinTimeoutM, MaxTimeoutM)
	}

	switch p.Type {
	case "http":
		if p.URL == "" {
			return invalid(at+".probe.url", "第 %d 条的 probe.url 为空", no)
		}
		if !strings.HasPrefix(p.URL, "http://") && !strings.HasPrefix(p.URL, "https://") {
			return invalid(at+".probe.url", "第 %d 条的 probe.url 必须以 http:// 或 https:// 开头", no)
		}
		u, err := url.Parse(p.URL)
		if err != nil {
			return invalid(at+".probe.url", "第 %d 条的 probe.url 无法解析：%s", no, p.URL)
		}
		if u.Host == "" {
			return invalid(at+".probe.url", "第 %d 条的 probe.url 缺少主机名：%s", no, p.URL)
		}
	case "tcp":
		if p.HostPort == "" {
			return invalid(at+".probe.hostPort", "第 %d 条的 probe.hostPort 为空（tcp 探针必填 host:port）", no)
		}
		host, port, err := net.SplitHostPort(p.HostPort)
		if err != nil || host == "" {
			return invalid(at+".probe.hostPort", "第 %d 条的 probe.hostPort「%s」不是 host:port 形式", no, p.HostPort)
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return invalid(at+".probe.hostPort", "第 %d 条的 probe.hostPort 端口「%s」不合法（1-65535）", no, port)
		}
	}

	e := p.Expect
	if e == nil {
		return nil
	}
	if e.Status != 0 && (e.Status < 100 || e.Status > 599) {
		return invalid(at+".probe.expect.status", "第 %d 条的 probe.expect.status %d 超出范围（100-599）", no, e.Status)
	}
	if len([]rune(e.BodyContains)) > MaxBodyContains {
		return invalid(at+".probe.expect.bodyContains",
			"第 %d 条的 probe.expect.bodyContains 太长（%d 字符，上限 %d）", no, len([]rune(e.BodyContains)), MaxBodyContains)
	}
	if e.BodyContains != "" && p.Type != "http" {
		return invalid(at+".probe.expect.bodyContains", "第 %d 条的 probe.expect.bodyContains 只对 http 探针有效", no)
	}
	if e.MaxMs < 0 || e.MaxMs > p.TimeoutMsOrDefault() {
		return invalid(at+".probe.expect.maxMs",
			"第 %d 条的 probe.expect.maxMs %d 超出范围（0-%d，不能大于 timeoutMs）", no, e.MaxMs, p.TimeoutMsOrDefault())
	}
	return nil
}

// ---------- 端口兼容解析 ----------

// parsePortEntry 解析 `22` 与 `{"port":22,"bind":"lan"}` 两种写法。
func parsePortEntry(raw json.RawMessage) (port int, bind string, ok bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0, "", false
	}
	if raw[0] == '{' {
		var obj struct {
			Port int    `json:"port"`
			Bind string `json:"bind"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil || obj.Port < 1 || obj.Port > 65535 {
			return 0, "", false
		}
		return obj.Port, obj.Bind, true
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil || n < 1 || n > 65535 {
		return 0, "", false
	}
	return n, "", true
}
