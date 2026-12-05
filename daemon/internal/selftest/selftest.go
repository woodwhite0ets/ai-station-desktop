// Package selftest 触发并缓存 `selftest --json` 的执行结果。
//
// 契约字段：ranAt / passed / failed / skipped / cases[{name,ok,detail}]。
// 真实 selftest 输出是 {"results":[{name,why,ok,detail}],"failed":n,"skipped":n,"at":"2006-01-02 15:04"}，
// 本包负责把后者映射成契约形态，并对并发触发做单飞（single-flight）保护。
package selftest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Case 对应契约的 cases 元素。
type Case struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Result 是 GET /api/selftest 的响应体。
// 契约 §7：没配外部自检命令时用内置检查，仍然 200；
// 只有当「连内置检查也做不了」才 available:false。
type Result struct {
	RanAt     string `json:"ranAt"`
	Passed    int    `json:"passed"`
	Failed    int    `json:"failed"`
	Skipped   int    `json:"skipped"`
	Cases     []Case `json:"cases"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// Executor 抽象命令执行，便于单测注入。
type Executor func(ctx context.Context, bin string, args []string) ([]byte, error)

// Runner 是带缓存与单飞的 selftest 执行器。
type Runner struct {
	Bin     string
	Args    []string
	Timeout time.Duration
	Exec    Executor
	// Now 便于测试内置检查的时间戳。
	Now func() time.Time

	mu      sync.Mutex
	last    *Result
	running chan struct{}
}

func (r *Runner) bin() string { return strings.TrimSpace(r.Bin) }

func (r *Runner) args() []string {
	if len(r.Args) > 0 {
		return r.Args
	}
	return []string{"--json"}
}

func (r *Runner) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return 180 * time.Second
}

// Cached 只返回上次结果，不触发执行（供 /api/overview 快速汇总）。
func (r *Runner) Cached() (Result, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		return Result{}, false
	}
	return *r.last, true
}

// Get 返回上次结果；若从未执行过则执行一次。
func (r *Runner) Get(ctx context.Context) Result {
	if res, ok := r.Cached(); ok {
		return res
	}
	return r.Run(ctx)
}

// Run 强制执行一次，并保证同一时刻只有一个进程在跑。
func (r *Runner) Run(ctx context.Context) Result {
	r.mu.Lock()
	if ch := r.running; ch != nil {
		r.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return Result{Cases: []Case{}, Available: false, Reason: "等待 selftest 超时"}
		}
		return r.Get(ctx)
	}
	done := make(chan struct{})
	r.running = done
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.running = nil
		r.mu.Unlock()
		close(done)
	}()

	res := r.execute(ctx)
	r.mu.Lock()
	r.last = &res
	r.mu.Unlock()
	return res
}

func (r *Runner) execute(ctx context.Context) Result {
	// 没配外部命令时跑内置检查（ARCHITECTURE §6.2），而不是直接说「没有能力」。
	if r.bin() == "" {
		return Builtin{Now: r.Now, Exec: r.builtinExec()}.Run(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()

	execFn := r.Exec
	if execFn == nil {
		execFn = defaultExec
	}
	out, err := execFn(ctx, r.bin(), r.args())
	if err != nil {
		return Result{Cases: []Case{}, Available: false, Reason: "selftest 执行失败: " + err.Error()}
	}
	res, perr := ParseOutput(out, time.Now())
	if perr != nil {
		return Result{Cases: []Case{}, Available: false, Reason: perr.Error()}
	}
	return res
}

// builtinExec 把测试注入的 Executor 适配成内置检查需要的变参签名。
func (r *Runner) builtinExec() func(context.Context, string, ...string) ([]byte, error) {
	if r.Exec == nil {
		return nil
	}
	exec := r.Exec
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec(ctx, name, args)
	}
}

func defaultExec(ctx context.Context, bin string, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	// selftest 有失败用例时退出码非零，但 stdout 仍是合法 JSON，优先解析 JSON。
	if out := stdout.Bytes(); len(bytes.TrimSpace(out)) > 0 && bytes.HasPrefix(bytes.TrimSpace(out), []byte("{")) {
		return out, nil
	}
	if err != nil {
		msg := bytes.TrimSpace(stderr.Bytes())
		if len(msg) > 0 {
			return nil, fmt.Errorf("%w: %s", err, string(msg))
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// wire 是真实 selftest --json 的形态。
type wire struct {
	Results []struct {
		Name   string `json:"name"`
		Why    string `json:"why"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	} `json:"results"`
	Failed  int    `json:"failed"`
	Skipped int    `json:"skipped"`
	At      string `json:"at"`
}

// ParseOutput 把 selftest 输出解析为契约结果。
func ParseOutput(out []byte, now time.Time) (Result, error) {
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return Result{}, fmt.Errorf("selftest 无输出")
	}
	var w wire
	if err := json.Unmarshal(out, &w); err != nil {
		return Result{}, fmt.Errorf("selftest 输出不是合法 JSON: %w", err)
	}
	res := Result{RanAt: ranAt(w.At, now), Failed: w.Failed, Skipped: w.Skipped, Available: true, Cases: make([]Case, 0, len(w.Results))}
	for _, c := range w.Results {
		detail := c.Detail
		if detail == "" {
			detail = c.Why
		}
		res.Cases = append(res.Cases, Case{Name: c.Name, OK: c.OK, Detail: detail})
		if c.OK {
			res.Passed++
		}
	}
	// failed 字段可能与用例不符（脚本统计口径），以用例为准兜底。
	if res.Failed == 0 && len(res.Cases) > 0 && res.Passed < len(res.Cases) {
		res.Failed = len(res.Cases) - res.Passed
	}
	return res, nil
}

// ranAt 把 "2006-01-02 15:04"（本地时区）转成 RFC3339；无法解析时用当前时间。
func ranAt(at string, now time.Time) string {
	at = string(bytes.TrimSpace([]byte(at)))
	for _, layout := range []string{"2006-01-02 15:04", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, at, time.Local); err == nil {
			return t.Format(time.RFC3339)
		}
	}
	return now.Format(time.RFC3339)
}
