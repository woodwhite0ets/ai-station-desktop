// Package execute 是「跑一条 argv」的唯一执行内核。
//
// 这个仓库里有两条路径要执行子进程：`POST /api/actions/{id}/run`（体检里的白名单动作）
// 与 `ai-stationd stack apply`（装配：真正把链路装起来）。两者的要求一模一样——
// 不经 shell、超时必须杀掉**整个进程组**、总/单步双预算、每步只留尾部 8 KiB 输出、
// 审计行只记 argv 与退出码不记输出——所以只实现一次，放在这里，两边共用。
//
// 契约：docs/API-CONTRACT.md §11（执行面）、docs/STACK-CONTRACT.md §4（安全边界）。
// 红线：exec.CommandContext(name, args...) —— 没有 sh -c，不拼接字符串，没有调用方能影响的参数。
package execute

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Runner 执行一条 argv（绝不经 shell）。生产实现是 NewRunner，测试注入替身。
type Runner func(ctx context.Context, argv []string) (exitCode int, output []byte, err error)

const (
	// MaxOutputBytes 是每步保留的输出上限（只留尾部）：不把 apt / 下载器的几 MB 输出攒在内存里。
	MaxOutputBytes = 8 << 10

	// KillGrace 是超时后 SIGTERM → SIGKILL 之间的宽限期：先让 apt/dpkg 自己收尾，
	// 宽限期结束后整组 SIGKILL，绝不留下持锁的孤儿进程。
	KillGrace = 5 * time.Second
)

// NewRunner 是唯一的生产执行器：Setpgid + 进程组终止（见 procgroup_*.go）。
func NewRunner() Runner { return NewRunnerWithGrace(KillGrace) }

// NewRunnerWithGrace 与 NewRunner 相同，只是宽限期可注入（测试用它把 5 秒压到毫秒）。
func NewRunnerWithGrace(grace time.Duration) Runner {
	return func(ctx context.Context, argv []string) (int, []byte, error) {
		if len(argv) == 0 {
			return -1, nil, errors.New("空命令")
		}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
		// 超过上限的输出只留尾部。
		tail := NewTailBuffer(MaxOutputBytes)
		cmd.Stdout, cmd.Stderr = tail, tail
		SetProcessGroup(cmd)
		cmd.Cancel = func() error { return TerminateProcessGroup(cmd, grace) }
		cmd.WaitDelay = grace + 2*time.Second
		err := cmd.Run()
		if ctx.Err() != nil {
			// 兜底：父进程退出后组里可能还有不理会 SIGTERM 的孙进程。
			KillProcessGroup(cmd)
		}
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
				if code < 0 {
					code = -1 // 被信号杀掉（含超时 kill）
				}
			} else {
				return -1, tail.Bytes(), err
			}
		}
		return code, tail.Bytes(), nil
	}
}

// Detached 断开 ctx 的取消信号：客户端断开连接不该让已经在跑的动作半路死掉。
//
// 时间预算仍然生效（调用方另起 WithTimeout 压在上面），所以这不会变成无处可逃的长任务。
func Detached(ctx context.Context) context.Context { return context.WithoutCancel(ctx) }

// Options 是执行预算。两条路径的取值不同（actions 300s/120s，装配单步更长），
// 但**预算语义**只有一份：总预算从开始干活那刻算起，单步预算管一条 argv。
type Options struct {
	StepTimeout  time.Duration
	TotalTimeout time.Duration
}

// Step 返回单步预算（未配置时按 120 秒兜底）。
func (o Options) Step() time.Duration {
	if o.StepTimeout > 0 {
		return o.StepTimeout
	}
	return 120 * time.Second
}

// Total 返回总预算（未配置时按 300 秒兜底）。
func (o Options) Total() time.Duration {
	if o.TotalTimeout > 0 {
		return o.TotalTimeout
	}
	return 300 * time.Second
}

// ActionResult 是一条 argv 的结局。既有「跑完了退出码几」，也有「为什么没跑完」。
type ActionResult struct {
	ExitCode int
	Output   []byte
	Duration time.Duration
	// NotStarted：总预算在开始前就用完了，这一条 argv 一次都没跑。
	NotStarted bool
	// TimedOut：单步预算用完，进程组被中止。
	TimedOut bool
	// TotalTimedOut：总预算用完，进程组被中止。
	TotalTimedOut bool
	// StartErr：根本跑不起来（ENOENT / 不是可执行文件），不是「跑完非零」。
	StartErr error
}

// OK 报告这条 argv 是否成功（退出码 0、没超时、没启动失败）。
func (r ActionResult) OK() bool {
	return !r.NotStarted && !r.TimedOut && !r.TotalTimedOut && r.StartErr == nil && r.ExitCode == 0
}

// Note 把结局翻成一句人话，并报告是否算失败。
//
// 措辞放在这里而不是各调用方：同一个失败在两处说法不同，用户就得学两套。
func (r ActionResult) Note(opt Options) (string, bool) {
	switch {
	case r.NotStarted:
		return "总预算 " + opt.Total().String() + " 已用完，这一步没有开始", true
	case r.TotalTimedOut:
		return "总预算 " + opt.Total().String() + " 用完：这一步连同它的进程组被中止", true
	case r.TimedOut:
		return "这一步超过 " + opt.Step().String() + "，连同进程组被中止", true
	case r.StartErr != nil:
		return "启动失败：" + r.StartErr.Error(), true
	case r.ExitCode != 0:
		return "退出码 " + strconv.Itoa(r.ExitCode), true
	}
	return "", false
}

// Run 在单步预算内跑一条 argv；总预算由调用方的 ctx 控制（这样多步共用一条预算）。
func Run(ctx context.Context, runner Runner, opt Options, argv []string) ActionResult {
	if runner == nil {
		runner = NewRunner()
	}
	if err := ctx.Err(); err != nil {
		return ActionResult{ExitCode: -1, NotStarted: true}
	}
	stepCtx, cancel := context.WithTimeout(ctx, opt.Step())
	defer cancel()
	start := time.Now()
	code, out, err := runner(stepCtx, argv)
	res := ActionResult{ExitCode: code, Output: out, Duration: time.Since(start)}
	res.TimedOut = stepCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil
	res.TotalTimedOut = ctx.Err() != nil
	if err != nil && !res.TimedOut && !res.TotalTimedOut {
		res.StartErr = err
	}
	return res
}

// ---------- 输出上限 ----------

// TailBuffer 只保留尾部 limit 字节：超长输出直接丢头部，不攒内存。
type TailBuffer struct {
	limit int
	buf   []byte
	// Dropped 记录是否丢过头部（对外报告「输出被截断」）。
	Dropped bool
}

// NewTailBuffer 建一个只留尾部 limit 字节的缓冲（limit<=0 时按 8 KiB）。
func NewTailBuffer(limit int) *TailBuffer {
	if limit <= 0 {
		limit = MaxOutputBytes
	}
	return &TailBuffer{limit: limit}
}

// Write 实现 io.Writer。
func (t *TailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n >= t.limit {
		t.buf = t.buf[:0]
		t.buf = append(t.buf, p[n-t.limit:]...)
		t.Dropped = true
		return n, nil
	}
	if over := len(t.buf) + n - t.limit; over > 0 {
		copy(t.buf, t.buf[over:])
		t.buf = t.buf[:len(t.buf)-over]
		t.Dropped = true
	}
	t.buf = append(t.buf, p...)
	return n, nil
}

// Bytes 返回当前保留下来的尾部。
func (t *TailBuffer) Bytes() []byte { return t.buf }

// ClampTail 把任意长度的输出压到尾部 limit 字节，并报告是否发生截断。
func ClampTail(b []byte, limit int) ([]byte, bool) {
	if limit <= 0 {
		return nil, len(b) > 0
	}
	if len(b) <= limit {
		return b, false
	}
	return b[len(b)-limit:], true
}

// ---------- 审计 ----------

// AppendAudit 追加一行审计：字段用制表符分隔，字段内的制表符与换行先抹平，
// 保证「一行一条、列不移位」。文件 0600（审计行里有本机路径与端口）。
//
// 只记事实（时间 / 步骤 / argv / 退出码 / 耗时），**绝不记命令输出**：
// 输出里可能有 token，而审计文件是长期留存的。
func AppendAudit(path string, at time.Time, fields ...string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	cols := make([]string, 0, len(fields)+1)
	cols = append(cols, at.Format(time.RFC3339))
	for _, f := range fields {
		cols = append(cols, Field(f))
	}
	line := strings.Join(cols, "\t") + "\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.WriteString(line)
	return err
}

// Field 去掉制表符与换行：审计行是「一行五列」，任何换行都会把表格撑坏。
func Field(s string) string {
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}
