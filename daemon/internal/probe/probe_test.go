package probe

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-station-desktop/daemon/internal/manifest"
)

func TestHTTPProbeOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"marker":"alive"}`))
	}))
	defer srv.Close()

	res := Prober{}.Run(context.Background(), manifest.Probe{
		Type: "http", URL: srv.URL + "/api/health",
		Expect: &manifest.Expect{Status: 200, BodyContains: "alive"},
	})
	if !res.OK || res.Err != "" {
		t.Fatalf("应当通过: %+v", res)
	}
}

func TestHTTPProbeStatusMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	res := Prober{}.Run(context.Background(), manifest.Probe{
		Type: "http", URL: srv.URL, Expect: &manifest.Expect{Status: 200},
	})
	if res.OK || !strings.Contains(res.Err, "502") || !strings.Contains(res.Err, "200") {
		t.Fatalf("502 应判失败并说明状态码: %+v", res)
	}
}

func TestHTTPProbeBodyContainsMiss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("pong"))
	}))
	defer srv.Close()

	res := Prober{}.Run(context.Background(), manifest.Probe{
		Type: "http", URL: srv.URL, Expect: &manifest.Expect{BodyContains: "alive"},
	})
	if res.OK || !strings.Contains(res.Err, "没有") {
		t.Fatalf("bodyContains 未命中应失败: %+v", res)
	}
}

// 响应体只读 64 KiB：标记放在上限之外就不该被判命中。
func TestHTTPProbeBodyIsLimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", DefaultMaxBody+1024)))
		_, _ = w.Write([]byte("FAR_MARKER"))
	}))
	defer srv.Close()

	res := Prober{}.Run(context.Background(), manifest.Probe{
		Type: "http", URL: srv.URL, Expect: &manifest.Expect{BodyContains: "FAR_MARKER"},
	})
	if res.OK {
		t.Fatalf("超过 64 KiB 的内容不该被读到: %+v", res)
	}
}

func TestHTTPProbeTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte("late"))
	}))
	defer srv.Close()

	res := Prober{}.Run(context.Background(), manifest.Probe{Type: "http", URL: srv.URL, TimeoutMs: 50})
	if res.OK || !strings.Contains(res.Err, "超时") {
		t.Fatalf("应判超时: %+v", res)
	}
}

func TestHTTPProbeMaxMsExceeded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(30 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	res := Prober{}.Run(context.Background(), manifest.Probe{
		Type: "http", URL: srv.URL, TimeoutMs: 2000, Expect: &manifest.Expect{MaxMs: 1},
	})
	if res.OK || !strings.Contains(res.Err, "超过上限") {
		t.Fatalf("超过 maxMs 应判失败: %+v", res)
	}
}

// 重定向最多跟一跳：跟一跳成功，跟两跳停在第二跳的 3xx 上。
func TestHTTPProbeRedirectLimit(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/one":
			http.Redirect(w, r, srv.URL+"/two", http.StatusFound)
		case "/two":
			http.Redirect(w, r, srv.URL+"/three", http.StatusFound)
		default:
			_, _ = w.Write([]byte("final"))
		}
	}))
	defer srv.Close()

	if res := (Prober{}).Run(context.Background(), manifest.Probe{Type: "http", URL: srv.URL + "/two"}); !res.OK {
		t.Fatalf("从第二跳起跟一跳应成功: %+v", res)
	}
	res := (Prober{}).Run(context.Background(), manifest.Probe{
		Type: "http", URL: srv.URL + "/one", Expect: &manifest.Expect{Status: 200},
	})
	if res.OK || !strings.Contains(res.Err, "302") {
		t.Fatalf("两次重定向应停在第二个 302 上而不是继续跟: %+v", res)
	}
}

func TestTCPProbeOKAndRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("无法监听本地端口")
	}
	addr := ln.Addr().String()
	defer ln.Close()

	if res := (Prober{}).Run(context.Background(), manifest.Probe{Type: "tcp", HostPort: addr}); !res.OK {
		t.Fatalf("监听中的端口应通过: %+v", res)
	}

	// 关掉之后同一个端口应连接被拒。
	_ = ln.Close()
	res := (Prober{}).Run(context.Background(), manifest.Probe{Type: "tcp", HostPort: addr, TimeoutMs: 500})
	if res.OK || res.Err == "" {
		t.Fatalf("关掉的端口应失败: %+v", res)
	}
}

// 未知类型（如 cmd）绝不执行任何东西，只如实报错。
func TestUnknownTypeNeverRuns(t *testing.T) {
	res := (Prober{}).Run(context.Background(), manifest.Probe{Type: "cmd"})
	if res.OK || !strings.Contains(res.Err, "不支持") {
		t.Fatalf("cmd 探针必须被拒: %+v", res)
	}
}

// HTTP 客户端可注入：换掉 Transport 就能完全不联网地测探针。
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPProbeClientInjection(t *testing.T) {
	var hits int
	p := Prober{HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			Request:    r,
		}, nil
	})}}
	res := p.Run(context.Background(), manifest.Probe{
		Type: "http", URL: "http://probe.invalid/health",
		Expect: &manifest.Expect{Status: 200, BodyContains: "ok"},
	})
	if !res.OK || hits != 1 {
		t.Fatalf("注入的客户端应被使用且只请求一次: %+v hits=%d", res, hits)
	}
}

func TestHTTPProbeMaxBodyInjected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("abcdef"))
	}))
	defer srv.Close()

	res := Prober{MaxBody: 4}.Run(context.Background(), manifest.Probe{
		Type: "http", URL: srv.URL, Expect: &manifest.Expect{BodyContains: "ef"},
	})
	if res.OK {
		t.Fatalf("响应体上限 4 字节时不该读到 ef: %+v", res)
	}
}
