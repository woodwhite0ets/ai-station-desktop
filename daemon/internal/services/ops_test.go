package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRestartDeniedCoversCriticalChannels(t *testing.T) {
	denied := []Item{
		{ID: "ssh", Kind: "system", Unit: "sshd"},
		{ID: "sshd", Kind: "system", Unit: "sshd.service"},
		{ID: "wireguard", Kind: "system", Unit: "wg-quick@wg0"},
		{ID: "net", Kind: "system", Unit: "NetworkManager.service"},
		{ID: "netd", Kind: "system", Unit: "systemd-networkd"},
		{ID: "fw", Kind: "system", Unit: "firewalld"},
		{ID: "cmd-only", Kind: "cmd", Unit: "pgrep -f x"},
		{ID: "no-unit", Kind: "system", Unit: ""},
	}
	for _, it := range denied {
		if ok, reason := RestartDenied(it); !ok {
			t.Fatalf("%s 应被禁止重启", it.ID)
		} else if reason == "" {
			t.Fatalf("%s 应给出原因", it.ID)
		}
	}

	allowed := []Item{
		{ID: "agent-workbench", Kind: "user", Unit: "agent-workbench.service"},
		{ID: "caddy", Kind: "system", Unit: "caddy.service"},
		{ID: "web", Kind: "docker", Unit: "web"},
	}
	for _, it := range allowed {
		if ok, reason := RestartDenied(it); ok {
			t.Fatalf("%s 应允许重启，却被拒绝：%s", it.ID, reason)
		}
	}
}

func testOps(t *testing.T, items string) (*Ops, *[]string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	if err := os.WriteFile(path, []byte(items), 0o644); err != nil {
		t.Fatal(err)
	}
	loader := &Loader{Path: path, Runner: fakeRunner{}, CacheTTL: time.Minute}
	calls := &[]string{}
	ops := &Ops{Loader: loader, Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, name+" "+strings.Join(args, " "))
		return []byte("line-1\nline-2\n"), nil
	}}
	return ops, calls
}

const opsInventory = `{"services":[
 {"id":"web","kind":"system","unit":"caddy.service","ports":[80]},
 {"id":"workbench","kind":"user","unit":"workbench.service"},
 {"id":"app","kind":"docker","unit":"app-container"},
 {"id":"ssh","kind":"system","unit":"sshd.service"},
 {"id":"probe","kind":"cmd","unit":"pgrep -f app"}
]}`

func TestOpsLogs(t *testing.T) {
	ops, calls := testOps(t, opsInventory)

	item, lines, err := ops.Logs(context.Background(), "web", 0)
	if err != nil {
		t.Fatalf("读日志失败: %v", err)
	}
	if item.ID != "web" || len(lines) != 2 {
		t.Fatalf("日志解析异常: %+v %v", item, lines)
	}
	if got := (*calls)[0]; !strings.HasPrefix(got, "journalctl -u caddy.service -n 50") {
		t.Fatalf("命令不对: %s", got)
	}

	// user 单元走 --user
	*calls = nil
	if _, _, err := ops.Logs(context.Background(), "workbench", 10); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*calls)[0], "--user -u workbench.service") {
		t.Fatalf("user 单元命令不对: %s", (*calls)[0])
	}

	// docker 走 docker logs --tail
	*calls = nil
	if _, _, err := ops.Logs(context.Background(), "app", 5); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix((*calls)[0], "docker logs --tail 5 app-container") {
		t.Fatalf("docker 日志命令不对: %s", (*calls)[0])
	}

	// 行数上限 200
	*calls = nil
	if _, _, err := ops.Logs(context.Background(), "web", 9999); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*calls)[0], "-n 200") {
		t.Fatalf("行数未收敛到 200: %s", (*calls)[0])
	}

	// 清单外 id 一律 404 语义，且不执行任何命令
	*calls = nil
	if _, _, err := ops.Logs(context.Background(), "../../etc/passwd", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("清单外 id 应返回 ErrNotFound，得到 %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("清单外 id 不应执行命令: %v", *calls)
	}
}

func TestOpsRestart(t *testing.T) {
	ops, calls := testOps(t, opsInventory)

	// 白名单内：执行 systemctl restart
	if _, err := ops.Restart(context.Background(), "web"); err != nil {
		t.Fatalf("允许的服务重启失败: %v", err)
	}
	if (*calls)[0] != "systemctl restart caddy.service" {
		t.Fatalf("重启命令不对: %s", (*calls)[0])
	}

	*calls = nil
	if _, err := ops.Restart(context.Background(), "workbench"); err != nil {
		t.Fatal(err)
	}
	if (*calls)[0] != "systemctl --user restart workbench.service" {
		t.Fatalf("user 单元重启命令不对: %s", (*calls)[0])
	}

	*calls = nil
	if _, err := ops.Restart(context.Background(), "app"); err != nil {
		t.Fatal(err)
	}
	if (*calls)[0] != "docker restart app-container" {
		t.Fatalf("docker 重启命令不对: %s", (*calls)[0])
	}

	// sshd：拒绝，且绝不执行命令
	*calls = nil
	if _, err := ops.Restart(context.Background(), "ssh"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("sshd 必须被拒绝，得到 %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("被拒绝的动作不应执行命令: %v", *calls)
	}

	// kind=cmd 也拒绝
	if _, err := ops.Restart(context.Background(), "probe"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("命令行探针必须被拒绝，得到 %v", err)
	}

	// 清单外
	if _, err := ops.Restart(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("清单外 id 应 ErrNotFound，得到 %v", err)
	}
}

func TestOpsUnavailableTool(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "services.json")
	if err := os.WriteFile(path, []byte(opsInventory), 0o644); err != nil {
		t.Fatal(err)
	}
	loader := &Loader{Path: path, Runner: fakeRunner{}, CacheTTL: time.Minute}
	ops := &Ops{Loader: loader, Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return nil, ErrUnavailable
	}}
	if _, _, err := ops.Logs(context.Background(), "web", 10); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("缺少工具时应返回 ErrUnavailable，得到 %v", err)
	}
	if _, err := ops.Restart(context.Background(), "web"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("缺少工具时重启应返回 ErrUnavailable，得到 %v", err)
	}
}
