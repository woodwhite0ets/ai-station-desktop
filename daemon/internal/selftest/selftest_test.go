package selftest

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const sample = `{
  "results": [
    {"name": "知识库真能查到", "why": "假死检测", "ok": true, "detail": "命中 2 条"},
    {"name": "体检定时器 enabled", "why": "漏跑要有后果", "ok": false, "detail": "未 enabled"}
  ],
  "failed": 1,
  "skipped": 0,
  "at": "2026-12-05 22:37"
}`

func TestParseOutputMapsContractFields(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	res, err := ParseOutput([]byte(sample), now)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if res.Passed != 1 || res.Failed != 1 || res.Skipped != 0 {
		t.Fatalf("计数错误: %+v", res)
	}
	if len(res.Cases) != 2 {
		t.Fatalf("用例数=%d", len(res.Cases))
	}
	if res.Cases[0].Name != "知识库真能查到" || !res.Cases[0].OK || res.Cases[0].Detail != "命中 2 条" {
		t.Fatalf("用例映射错误: %+v", res.Cases[0])
	}
	if _, err := time.Parse(time.RFC3339, res.RanAt); err != nil {
		t.Fatalf("ranAt 不是 RFC3339: %q", res.RanAt)
	}
}

func TestParseOutputFallbacks(t *testing.T) {
	// detail 缺失时回退 why；failed 与用例不符时以用例为准。
	out := `{"results":[{"name":"a","why":"原因A","ok":false}],"failed":0,"skipped":2,"at":"2006-01-02 15:04"}`
	res, err := ParseOutput([]byte(out), time.Now())
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if res.Cases[0].Detail != "原因A" {
		t.Fatalf("详情回退失败: %q", res.Cases[0].Detail)
	}
	if res.Failed != 1 {
		t.Fatalf("失败数兜底错误: %d", res.Failed)
	}
	if _, err := ParseOutput([]byte("  "), time.Now()); err == nil {
		t.Fatal("空输出应报错")
	}
	if _, err := ParseOutput([]byte("not json"), time.Now()); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

func TestRunnerRunCachesAndSingleFlight(t *testing.T) {
	var calls atomic.Int32
	runner := &Runner{
		Bin:     "selftest",
		Timeout: 5 * time.Second,
		Exec: func(ctx context.Context, bin string, args []string) ([]byte, error) {
			calls.Add(1)
			if bin != "selftest" || len(args) != 1 || args[0] != "--json" {
				return nil, errors.New("参数不符合契约")
			}
			time.Sleep(50 * time.Millisecond)
			return []byte(sample), nil
		},
	}

	if _, ok := runner.Cached(); ok {
		t.Fatal("初始不应有缓存")
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := runner.Run(context.Background())
			if res.Passed != 1 {
				t.Errorf("结果异常: %+v", res)
			}
		}()
	}
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("并发触发应单飞，实际执行 %d 次", got)
	}
	if _, ok := runner.Cached(); !ok {
		t.Fatal("执行后应有缓存")
	}
}

func TestRunnerExecFailure(t *testing.T) {
	runner := &Runner{
		Bin:     "selftest",
		Timeout: time.Second,
		Exec: func(ctx context.Context, bin string, args []string) ([]byte, error) {
			return nil, errors.New("exit status 127")
		},
	}
	res := runner.Get(context.Background())
	if res.Available || res.Reason == "" || len(res.Cases) != 0 {
		t.Fatalf("失败路径应返回 available:false + reason 且无用例: %+v", res)
	}

	// 缺省参数应为 --json
	r2 := &Runner{Bin: "selftest", Timeout: time.Second, Exec: func(ctx context.Context, bin string, args []string) ([]byte, error) {
		if bin != "selftest" || len(args) != 1 || args[0] != "--json" {
			return nil, errors.New("缺省参数错误")
		}
		return []byte(sample), nil
	}}
	if res := r2.Get(context.Background()); res.Reason != "" {
		t.Fatalf("缺省参数路径失败: %+v", res)
	}
}

func TestRunnerWithoutConfiguredCommand(t *testing.T) {
	var calledBin string
	r := &Runner{Timeout: time.Second, Exec: func(ctx context.Context, bin string, args []string) ([]byte, error) {
		if bin == "selftest" {
			calledBin = bin
		}
		// 内置检查会调 systemctl：这里统一返回非零，等价于「单元未运行」
		return nil, errors.New("inactive")
	}}
	res := r.Get(context.Background())
	if calledBin != "" {
		t.Fatal("未配置外部命令时不应执行 selftest")
	}
	// 现在会跑内置检查：必须有用例，且状态是「能判定」
	if len(res.Cases) == 0 {
		t.Fatalf("未配外部命令应回落内置检查: %+v", res)
	}
	if !res.Available {
		t.Fatalf("本机应能判定内置检查: %+v", res)
	}
}
