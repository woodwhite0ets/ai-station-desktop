package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestExecRunnerDispatchesByKind(t *testing.T) {
	var got []string
	r := ExecRunner{
		Timeout: 500 * time.Millisecond,
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			got = append(got, name+" "+strings.Join(args, " "))
			return nil, nil
		},
	}

	if !r.UnitActive("system", "caddy.service") {
		t.Fatal("system 单元应判定为 active")
	}
	if r.UnitActive("user", "agent.service") != true {
		t.Fatal("user 单元应判定为 active")
	}
	if !r.UnitActive("docker", "litellm") {
		t.Fatal("docker 容器应判定为 active")
	}

	want := []string{
		"systemctl is-active --quiet caddy.service",
		"systemctl --user is-active --quiet agent.service",
		"docker inspect -f {{.State.Running}} litellm",
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("第 %d 条命令 = %q，期望 %q", i+1, got[i], w)
		}
	}
}

func TestExecRunnerInactiveAndMissing(t *testing.T) {
	r := ExecRunner{Timeout: 200 * time.Millisecond, Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return nil, errors.New("exit status 3")
	}}
	if r.UnitActive("system", "x.service") {
		t.Fatal("非零退出应判定为 inactive")
	}
	if r.UnitActive("docker", "missing") {
		t.Fatal("容器不存在应判定为 inactive")
	}
	if r.UnitActive("system", "") {
		t.Fatal("空 unit 必须 false")
	}
}
