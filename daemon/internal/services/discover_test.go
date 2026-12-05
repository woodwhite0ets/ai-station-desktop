package services

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDiscoverItems(t *testing.T) {
	d := &Discoverer{Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		switch {
		case name == "systemctl" && len(args) > 0 && args[0] == "--user":
			return []byte("workbench.service loaded active running Agent workbench\n"), nil
		case name == "systemctl":
			return []byte(strings.Join([]string{
				"sshd.service          loaded active running OpenSSH server daemon",
				"caddy.service         loaded active running Caddy web server",
				"systemd-journald.service loaded active running Journal Service",
				"dbus.service          loaded active running D-Bus System Message Bus",
				"cron.service          loaded active running Regular background program",
			}, "\n") + "\n"), nil
		case name == "docker":
			return []byte("app\tnginx:alpine\t0.0.0.0:8080->80/tcp, :::8080->80/tcp\nnoport\tredis:7\t\n"), nil
		}
		return nil, errors.New("no " + name)
	}}

	items := d.Items(context.Background())
	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if _, ok := byID["sshd"]; !ok {
		t.Fatalf("sshd 应被发现: %+v", items)
	}
	if _, ok := byID["caddy"]; !ok {
		t.Fatalf("caddy 应被发现: %+v", items)
	}
	for _, noise := range []string{"systemd-journald", "dbus", "cron"} {
		if _, ok := byID[noise]; ok {
			t.Fatalf("内部单元 %s 不应出现在发现结果里", noise)
		}
	}
	if it := byID["workbench"]; it.Kind != "user" {
		t.Fatalf("user 单元来源不对: %+v", it)
	}
	app := byID["app"]
	if app.Kind != "docker" || len(app.Ports) != 1 || app.Ports[0] != 8080 {
		t.Fatalf("docker 端口解析错误: %+v", app)
	}
	if app.Desc != "nginx:alpine" {
		t.Fatalf("docker 镜像名应作为描述: %q", app.Desc)
	}
	for _, it := range items {
		if it.Source != "discovered" {
			t.Fatalf("来源标记错误: %+v", it)
		}
	}
}

func TestDiscoverDegradesWithoutTools(t *testing.T) {
	d := &Discoverer{Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return nil, errors.New("executable file not found")
	}}
	if items := d.Items(context.Background()); len(items) != 0 {
		t.Fatalf("没有任何工具时应返回空列表，得到 %+v", items)
	}
}

func TestLoaderFallsBackToDiscovery(t *testing.T) {
	d := &Discoverer{Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" && len(args) > 0 && args[0] == "--user" {
			return nil, errors.New("no user bus")
		}
		if name == "systemd-generic" {
			return nil, nil
		}
		switch name {
		case "systemctl":
			return []byte("caddy.service loaded active running Caddy\n"), nil
		case "docker":
			return nil, errors.New("no docker")
		}
		return nil, errors.New("unexpected")
	}}

	// 完全没配清单
	l := &Loader{Runner: fakeRunner{}, CacheTTL: -1, Discover: d}
	resp := l.Get()
	if !resp.Available || len(resp.Items) != 1 || resp.Items[0].ID != "caddy" {
		t.Fatalf("未配清单时应自动发现: %+v", resp)
	}
	if !strings.Contains(resp.Reason, "未配置服务清单") {
		t.Fatalf("应说明这是自动发现结果: %q", resp.Reason)
	}

	// 配了但文件不存在
	l2 := &Loader{Path: "/nonexistent/services.json", Runner: fakeRunner{}, CacheTTL: -1, Discover: d}
	resp = l2.Get()
	if len(resp.Items) != 1 {
		t.Fatalf("清单读不到时也应自动发现: %+v", resp)
	}
	if !strings.Contains(resp.Reason, "读不到") {
		t.Fatalf("应说明清单读不到: %q", resp.Reason)
	}
}

func TestLoaderDiscoveryEmptyIsHonest(t *testing.T) {
	l := &Loader{Runner: fakeRunner{}, CacheTTL: -1, Discover: &Discoverer{Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return nil, errors.New("nothing")
	}}}
	resp := l.Get()
	if resp.Available {
		t.Fatal("发现不到任何服务时 available 应为 false")
	}
	if len(resp.Items) != 0 || resp.Reason == "" {
		t.Fatalf("应返回空列表 + 说明: %+v", resp)
	}
}
