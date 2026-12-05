package selftest

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func fixedNow() time.Time { return time.Date(2026, 12, 6, 2, 0, 0, 0, time.Local) }

func TestBuiltinRunProducesCases(t *testing.T) {
	var calls []string
	b := Builtin{
		Now: fixedNow,
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			// sshd 与 docker 都当作在跑
			return []byte{}, nil
		},
	}
	res := b.Run(context.Background())
	if !res.Available {
		t.Fatalf("内置检查应可用: %+v", res)
	}
	if len(res.Cases) != 4 {
		t.Fatalf("应有 4 条内置用例，实际 %d: %+v", len(res.Cases), res.Cases)
	}
	if res.RanAt == "" {
		t.Fatal("ranAt 不应为空")
	}
	if res.Passed+res.Failed+res.Skipped != len(res.Cases) {
		t.Fatalf("计数不一致: %+v", res)
	}
	names := map[string]bool{}
	for _, c := range res.Cases {
		names[c.Name] = true
	}
	for _, want := range []string{"磁盘水位安全", "内存水位安全", "SSH 服务存活", "容器运行时存活"} {
		if !names[want] {
			t.Fatalf("缺少用例 %q: %+v", want, res.Cases)
		}
	}
	if len(calls) == 0 {
		t.Fatal("应至少调用一次 systemctl")
	}
}

func TestBuiltinReportsFailures(t *testing.T) {
	b := Builtin{
		Now: fixedNow,
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return nil, errors.New("inactive")
		},
	}
	res := b.Run(context.Background())
	if res.Failed == 0 {
		t.Fatalf("单元都不活跃时应有用例失败: %+v", res)
	}
	var ssh Case
	for _, c := range res.Cases {
		if c.Name == "SSH 服务存活" {
			ssh = c
		}
	}
	if ssh.OK || !strings.Contains(ssh.Detail, "未运行") {
		t.Fatalf("SSH 用例应如实报未运行: %+v", ssh)
	}
}

func TestBuiltinSkipsDockerWhenAbsent(t *testing.T) {
	// 用一个必然不存在的路径技巧无法隐藏 docker，这里改为断言：
	// 没有 docker 时该用例标记为「跳过」而不是失败（机器上装了 docker 就跳过此断言）。
	if _, err := exec.LookPath("docker"); err == nil {
		t.Skip("本机装了 docker，跳过该断言")
	}
	b := Builtin{Now: fixedNow, Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return []byte{}, nil
	}}
	res := b.Run(context.Background())
	for _, c := range res.Cases {
		if c.Name == "容器运行时存活" {
			if !strings.HasPrefix(c.Detail, "跳过") {
				t.Fatalf("没有 docker 时应标为跳过: %+v", c)
			}
			if res.Skipped != 1 {
				t.Fatalf("skipped 应为 1，实际 %d（cases=%+v）", res.Skipped, res.Cases)
			}
		}
	}
}

func TestRunnerUsesBuiltinWhenNoExternalCommand(t *testing.T) {
	r := &Runner{Now: fixedNow, Timeout: time.Second}
	res := r.Get(context.Background())
	if len(res.Cases) == 0 {
		t.Fatalf("未配外部命令应回落内置检查: %+v", res)
	}
}
