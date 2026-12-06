package execute

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ---------- 预算 ----------

func TestRunAppliesStepBudget(t *testing.T) {
	runner := func(ctx context.Context, argv []string) (int, []byte, error) {
		<-ctx.Done() // 真实现里由进程组终止结束，这里模拟「跑不完」
		return -1, nil, nil
	}
	opt := Options{StepTimeout: 20 * time.Millisecond, TotalTimeout: 5 * time.Second}
	res := Run(context.Background(), runner, opt, []string{"sleep", "30"})
	if !res.TimedOut {
		t.Fatalf("单步超时必须标记 TimedOut：%+v", res)
	}
	if res.TotalTimedOut {
		t.Fatal("总预算没用完，不该标 TotalTimedOut")
	}
	note, failed := res.Note(opt)
	if !failed || !strings.Contains(note, "连同进程组被中止") {
		t.Fatalf("说明应指出进程组被中止：%q", note)
	}
}

func TestRunAppliesTotalBudget(t *testing.T) {
	runner := func(ctx context.Context, argv []string) (int, []byte, error) {
		time.Sleep(80 * time.Millisecond) // 故意不理会 ctx
		return 0, []byte("太晚了"), nil
	}
	opt := Options{StepTimeout: 5 * time.Second, TotalTimeout: 20 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), opt.TotalTimeout)
	defer cancel()
	res := Run(ctx, runner, opt, []string{"sleep", "30"})
	if !res.TotalTimedOut {
		t.Fatalf("总预算用完必须标记 TotalTimedOut：%+v", res)
	}
	if note, failed := res.Note(opt); !failed || !strings.Contains(note, "总预算") {
		t.Fatalf("说明应指出总预算：%q", note)
	}
}

func TestRunNeverStartsWhenBudgetAlreadyGone(t *testing.T) {
	called := false
	runner := func(ctx context.Context, argv []string) (int, []byte, error) {
		called = true
		return 0, nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := Run(ctx, runner, Options{}, []string{"echo", "x"})
	if called {
		t.Fatal("预算已经用完时不该再起进程")
	}
	if !res.NotStarted {
		t.Fatalf("必须标记 NotStarted：%+v", res)
	}
	if note, failed := res.Note(Options{}); !failed || !strings.Contains(note, "没有开始") {
		t.Fatalf("说明应指出这一步没有开始：%q", note)
	}
}

func TestRunReportsStartFailure(t *testing.T) {
	want := errors.New("no such file")
	runner := func(ctx context.Context, argv []string) (int, []byte, error) {
		return -1, nil, want
	}
	res := Run(context.Background(), runner, Options{}, []string{"/nope"})
	note, failed := res.Note(Options{})
	if !failed || !strings.Contains(note, "启动失败") || !strings.Contains(note, want.Error()) {
		t.Fatalf("启动失败要原样说清：%q", note)
	}
}

func TestRunKeepsExitCode(t *testing.T) {
	runner := func(ctx context.Context, argv []string) (int, []byte, error) {
		return 3, []byte("boom"), nil
	}
	res := Run(context.Background(), runner, Options{}, []string{"x"})
	if res.OK() {
		t.Fatal("退出码 3 不算成功")
	}
	note, failed := res.Note(Options{})
	if !failed || note != "退出码 3" {
		t.Fatalf("说明=%q，期望「退出码 3」", note)
	}
	if string(res.Output) != "boom" {
		t.Fatalf("输出必须原样带回：%q", res.Output)
	}
}

// ---------- 输出上限 ----------

func TestTailBufferKeepsTail(t *testing.T) {
	tb := NewTailBuffer(8)
	for _, chunk := range []string{"aaaa", "bbbb", "cccc", "dddd"} {
		if _, err := tb.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if got := string(tb.Bytes()); got != "ccccdddd" {
		t.Fatalf("尾部=%q，期望 ccccdddd", got)
	}
	if !tb.Dropped {
		t.Fatal("丢过头部必须记下来")
	}
	if _, err := tb.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	if got := string(tb.Bytes()); got != "23456789" {
		t.Fatalf("单次超长写入的尾部=%q，期望 23456789", got)
	}
}

func TestClampTail(t *testing.T) {
	body, truncated := ClampTail([]byte("0123456789"), 4)
	if string(body) != "6789" || !truncated {
		t.Fatalf("body=%q truncated=%v", body, truncated)
	}
	body, truncated = ClampTail([]byte("abc"), 4)
	if string(body) != "abc" || truncated {
		t.Fatalf("没超限就不该截断：%q %v", body, truncated)
	}
}

// ---------- 审计 ----------

func TestAppendAuditLineIsTabSeparated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "apply.log")
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := AppendAudit(path, at, "magpie/install", "curl\n-x\tevil", "0", "1.2s"); err != nil {
		t.Fatal(err)
	}
	if err := AppendAudit(path, at, "kb/verify", "[]", "0", "1ms"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("应当是两行：%q", string(b))
	}
	for _, line := range lines {
		// 两条审计的字段数不同（装配 5 个、动作 4 个），但都必须「一行一条、列数固定」。
		if n := len(strings.Split(line, "\t")); n != 6 && n != 5 {
			t.Fatalf("列数不对：%q（%d 列）", line, n)
		}
	}
	if !strings.HasPrefix(lines[0], "2026-01-02T03:04:05Z\t") {
		t.Fatalf("第一列必须是 RFC3339 时间：%q", lines[0])
	}
	if strings.Contains(string(b), "\n-x") {
		t.Fatal("字段里的换行必须被抹平，否则审计表会断行")
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("审计日志权限=%o，期望 600", perm)
	}
}

func TestAppendAuditWithoutPathIsNoop(t *testing.T) {
	if err := AppendAudit("", time.Now(), "x"); err != nil {
		t.Fatalf("没配日志路径时不该报错：%v", err)
	}
}

// ---------- 进程组 ----------

func TestRunnerKillsWholeProcessGroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只在 Linux 上用 /proc 判定进程存活")
	}
	grace := 300 * time.Millisecond
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	argv := []string{"/bin/sh", "-c", `sh -c 'trap "" TERM; sleep 30' & echo $! > ` + pidFile + `; wait`}
	if _, _, err := NewRunnerWithGrace(grace)(ctx, argv); err != nil {
		t.Fatalf("Runner 返回错误: %v", err)
	}
	pid := waitForPid(t, pidFile)
	if pid == 0 {
		t.Skip("拿不到孙进程 pid（环境里没有 /bin/sh 或 sleep），跳过")
	}
	if !waitProcessGone(pid, grace+3*time.Second) {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
		t.Fatalf("超时后孙进程 %d 仍存活：只杀了父进程，会留下持锁的孤儿", pid)
	}
}

func TestDetachedSurvivesCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Detached(ctx).Err(); err != nil {
		t.Fatalf("Detached 之后的 ctx 不该被取消：%v", err)
	}
}

// ---------- 助手 ----------

func waitForPid(t *testing.T, path string) int {
	t.Helper()
	for i := 0; i < 100; i++ {
		if b, err := os.ReadFile(path); err == nil {
			if n, convErr := strconv.Atoi(strings.TrimSpace(string(b))); convErr == nil && n > 0 {
				return n
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return 0
}

func waitProcessGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if _, err := os.Stat("/proc/" + strconv.Itoa(pid)); errors.Is(err, os.ErrNotExist) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}
