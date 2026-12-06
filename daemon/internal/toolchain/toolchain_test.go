package toolchain

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestScanOnlyAllowlistedTools(t *testing.T) {
	installed := map[string]string{
		"claude": "/usr/local/bin/claude",
		"git":    "/usr/bin/git",
	}
	s := &Scanner{
		CacheTTL: -1,
		LookPath: func(cmd string) (string, error) {
			if p, ok := installed[cmd]; ok {
				return p, nil
			}
			return "", errors.New("not found")
		},
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return []byte(name + " 1.2.3\nsecond line"), nil
		},
	}
	resp := s.Scan(context.Background())
	if !resp.Available {
		t.Fatalf("应可用: %+v", resp)
	}
	if len(resp.Items) != len(allowlist) {
		t.Fatalf("条目数=%d，应为白名单长度 %d", len(resp.Items), len(allowlist))
	}
	byID := map[string]Tool{}
	for _, it := range resp.Items {
		byID[it.ID] = it
	}
	if !byID["claude"].Installed || byID["claude"].Version != "claude 1.2.3" {
		t.Fatalf("claude 解析错误: %+v", byID["claude"])
	}
	if byID["claude"].Path != "/usr/local/bin/claude" {
		t.Fatalf("路径不对: %+v", byID["claude"])
	}
	if byID["aider"].Installed {
		t.Fatalf("没装的不该标记为已安装: %+v", byID["aider"])
	}
	if byID["aider"].Hint == "" {
		t.Fatal("未安装的条目应带安装提示")
	}
	if got, total := Counts(resp); got != 2 || total != len(allowlist) {
		t.Fatalf("计数错误: %d/%d", got, total)
	}
}

func TestScanVersionFailureStillCountsAsInstalled(t *testing.T) {
	s := &Scanner{
		CacheTTL: -1,
		LookPath: func(cmd string) (string, error) {
			if cmd == "tmux" {
				return "/usr/bin/tmux", nil
			}
			return "", errors.New("not found")
		},
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return nil, errors.New("exit status 1")
		},
	}
	resp := s.Scan(context.Background())
	for _, it := range resp.Items {
		if it.ID == "tmux" {
			if !it.Installed {
				t.Fatal("装了但版本失败，仍应算已安装")
			}
			if it.Note == "" {
				t.Fatal("应说明版本读取失败")
			}
			return
		}
	}
	t.Fatal("没找到 tmux")
}

func TestScanCaches(t *testing.T) {
	var calls int32
	s := &Scanner{
		CacheTTL: time.Minute,
		LookPath: func(cmd string) (string, error) {
			atomic.AddInt32(&calls, 1) // 并发扫描，计数必须原子
			return "", errors.New("no")
		},
	}
	s.Scan(context.Background())
	first := atomic.LoadInt32(&calls)
	s.Scan(context.Background())
	after := atomic.LoadInt32(&calls)
	if after != first {
		t.Fatalf("第二次应命中缓存，实际又查了 %d 次", after-first)
	}
	if first != int32(len(allowlist)) {
		t.Fatalf("首次应查 %d 次，实际 %d", len(allowlist), first)
	}
}

func TestFirstLine(t *testing.T) {
	if got := firstLine([]byte("  v1.2.3  \r\nrest")); got != "v1.2.3" {
		t.Fatalf("解析错误: %q", got)
	}
	long := strings.Repeat("x", 200)
	if got := firstLine([]byte(long)); len(got) != 80 {
		t.Fatalf("超长未截断: %d", len(got))
	}
}

// Cached 只读缓存：绝不触发扫描（doctor 靠它保证不产生子进程）。
func TestCachedNeverScans(t *testing.T) {
	lookCalls, execCalls := 0, 0
	s := &Scanner{
		LookPath: func(string) (string, error) { lookCalls++; return "", errors.New("not found") },
		Exec: func(context.Context, string, ...string) ([]byte, error) {
			execCalls++
			return []byte("x"), nil
		},
	}
	if _, ok := s.Cached(); ok {
		t.Fatalf("没扫过时 Cached 应返回 ok=false")
	}
	if lookCalls != 0 || execCalls != 0 {
		t.Fatalf("Cached 触发了探测：lookPath=%d exec=%d", lookCalls, execCalls)
	}
}
