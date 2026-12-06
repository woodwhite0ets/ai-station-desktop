// Package probe 执行清单里声明的 http / tcp 探针。
//
// 安全边界：这里只会发 HTTP GET 或做一次 TCP 连接，**不执行任何命令**；
// 契约之外的探针类型（如 cmd）一律拒绝。
package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"ai-station-desktop/daemon/internal/manifest"
)

// DefaultMaxBody 是读取响应体的上限：探针只看关键片段，不把大响应读进内存。
const DefaultMaxBody = 64 << 10

// Result 是一次探针的结论（对应 /api/services 条目的 probe 字段）。
type Result struct {
	OK  bool
	Ms  int
	Err string
}

// Prober 执行探针。零值可用：默认 HTTP 客户端跟随 1 次重定向、不走环境代理。
type Prober struct {
	// HTTP 可注入替身；nil 时用包内共享客户端。
	HTTP *http.Client
	// MaxBody 读取响应体上限，默认 64 KiB。
	MaxBody int64
}

// defaultClient 是包内共享的 HTTP 客户端：一个 Transport 反复用，连接可复用。
// 不能每次探测新建 Transport，否则 200 条 × 每 3 秒刷新会持续产生一次性连接池。
var defaultClient = &http.Client{
	Transport: &http.Transport{Proxy: nil},
	CheckRedirect: func(_ *http.Request, via []*http.Request) error {
		if len(via) >= 2 {
			return http.ErrUseLastResponse // 最多跟一跳，再跳就停在 3xx 上
		}
		return nil
	},
}

// Run 按 spec 执行一次探针；调用方给的 ctx 与 spec 的超时取先到者。
func (p Prober) Run(ctx context.Context, spec manifest.Probe) Result {
	timeout := time.Duration(spec.TimeoutMsOrDefault()) * time.Millisecond
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	var res Result
	switch spec.Type {
	case "http":
		res = p.runHTTP(runCtx, spec)
	case "tcp":
		res = p.runTCP(runCtx, spec, timeout)
	default:
		// 不认识的类型绝不退化成任何执行行为，直接如实报错。
		return Result{OK: false, Err: fmt.Sprintf("不支持的探针类型「%s」：只允许 http 与 tcp", spec.Type)}
	}
	res.Ms = int(time.Since(start).Milliseconds())
	if res.Err == "" && spec.Expect != nil && spec.Expect.MaxMs > 0 && res.Ms > spec.Expect.MaxMs {
		res.OK = false
		res.Err = fmt.Sprintf("耗时 %dms 超过上限 %dms", res.Ms, spec.Expect.MaxMs)
	}
	return res
}

func (p Prober) runHTTP(ctx context.Context, spec manifest.Probe) Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.URL, nil)
	if err != nil {
		return Result{Err: "探针地址无法构造请求：" + spec.URL}
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return Result{Err: humanError(err, spec.URL)}
	}
	defer func() { _ = resp.Body.Close() }()

	limit := p.MaxBody
	if limit <= 0 {
		limit = DefaultMaxBody
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit))

	e := spec.Expect
	if e != nil && e.Status != 0 && resp.StatusCode != e.Status {
		return Result{Err: fmt.Sprintf("状态码 %d 不等于期望的 %d", resp.StatusCode, e.Status)}
	}
	if e != nil && e.BodyContains != "" {
		if readErr != nil {
			return Result{Err: "读响应体失败：" + readErr.Error()}
		}
		if !strings.Contains(string(body), e.BodyContains) {
			return Result{Err: fmt.Sprintf("响应体里没有「%s」", e.BodyContains)}
		}
	}
	return Result{OK: true}
}

func (p Prober) runTCP(ctx context.Context, spec manifest.Probe, timeout time.Duration) Result {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", spec.HostPort)
	if err != nil {
		return Result{Err: humanError(err, spec.HostPort)}
	}
	_ = conn.Close()
	return Result{OK: true}
}

// client 返回注入的客户端，没有就用包内共享客户端。
//
// 共享客户端不走环境代理是有意为之：探针只打本机或局域网，http_proxy 把请求劫到
// 别处只会让「服务明明在跑」显示成失败。
func (p Prober) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return defaultClient
}

// humanError 把底层网络错误翻译成前端能直接展示的中文。
func humanError(err error, target string) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "探针超时：" + target + " 没有响应"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "探针超时：" + target + " 没有响应"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "connection refused"):
		return "连接被拒：" + target + " 没有在监听"
	case strings.Contains(msg, "no such host"):
		return "域名解析失败：" + target
	case strings.Contains(msg, "no route to host"):
		return "网络不可达：" + target
	}
	return "请求失败：" + msg
}
