// 服务自动发现：用户没配 servicesPath 时，用只读命令发现本机在跑的服务，
// 让新装的机器立刻有东西可看（ARCHITECTURE §6.1）。
//
// 安全边界：只用固定参数调用 systemctl / docker，不拼接用户输入，
// 不执行清单里的任何 shell 字符串。
package services

import (
	"bufio"
	"context"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// systemd 内部单元与登录会话类单元不是「用户的服务」，发现时过滤掉。
var discoveredSkip = regexp.MustCompile(`^(systemd-|dbus|polkit|udisks|accounts-daemon|avahi|packagekit|rtkit|colord|upower|gdm|sddm|lightdm|user@|serial-getty@|getty@|ssh-agent|cron|anacron|wpa_supplicant|ModemManager|NetworkManager-wait|thermald|irqbalance|bluetooth|switcheroo|cups|whoopsie|kerneloops|snapd|unattended-upgrades)`)

// dockerPorts 从 `0.0.0.0:8080->80/tcp` 里取宿主端口。
var dockerPortRe = regexp.MustCompile(`(?:0\.0\.0\.0|\[::\]|:::)?:(\d+)->`)

// Discoverer 用只读命令发现本机服务。
type Discoverer struct {
	// Exec 便于测试注入；默认 exec.CommandContext。
	Exec func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Timeout 单条命令超时。
	Timeout time.Duration
}

func (d *Discoverer) exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	if d.Exec != nil {
		return d.Exec(ctx, name, args...)
	}
	to := d.Timeout
	if to <= 0 {
		to = 3 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	return exec.CommandContext(cctx, name, args...).Output()
}

// Items 返回发现到的服务；两台来源都不可用时返回空列表（不报错）。
func (d *Discoverer) Items(ctx context.Context) []Item {
	items := []Item{}
	items = append(items, d.systemd(ctx, "system", false)...)
	items = append(items, d.systemd(ctx, "user", true)...)
	items = append(items, d.docker(ctx)...)

	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		return items[i].ID < items[j].ID
	})
	if len(items) > 60 {
		items = items[:60]
	}
	return items
}

func (d *Discoverer) systemd(ctx context.Context, kind string, user bool) []Item {
	args := []string{"list-units", "--type=service", "--state=running", "--no-legend", "--no-pager", "--plain"}
	if user {
		args = append([]string{"--user"}, args...)
	}
	out, err := d.exec(ctx, "systemctl", args...)
	if err != nil {
		return nil
	}
	items := []Item{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 0 || !strings.HasSuffix(fields[0], ".service") {
			continue
		}
		unit := fields[0]
		base := strings.TrimSuffix(unit, ".service")
		if discoveredSkip.MatchString(base) {
			continue
		}
		desc := ""
		if len(fields) > 4 {
			desc = strings.Join(fields[4:], " ")
		}
		items = append(items, Item{
			ID:      base,
			Kind:    kind,
			Unit:    unit,
			Active:  true,
			ProbeOk: true, // 发现的就是 running；没有端口可探，用单元状态作信号
			Ports:   []int{},
			Desc:    desc,
			Source:  "discovered",
		})
	}
	return items
}

func (d *Discoverer) docker(ctx context.Context) []Item {
	out, err := d.exec(ctx, "docker", "ps", "--format", "{{.Names}}\t{{.Image}}\t{{.Ports}}")
	if err != nil {
		return nil
	}
	items := []Item{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		name := strings.TrimSpace(parts[0])
		if name == "" {
			continue
		}
		image := ""
		if len(parts) > 1 {
			image = strings.TrimSpace(parts[1])
		}
		// 同一条映射会同时出现在 0.0.0.0 与 [::] 两行，按端口去重
		ports := []int{}
		seen := map[int]bool{}
		if len(parts) > 2 {
			for _, m := range dockerPortRe.FindAllStringSubmatch(parts[2], -1) {
				p, err := strconv.Atoi(m[1])
				if err == nil && p > 0 && !seen[p] {
					seen[p] = true
					ports = append(ports, p)
				}
			}
		}
		items = append(items, Item{
			ID:      name,
			Kind:    "docker",
			Unit:    name,
			Active:  true,
			ProbeOk: probePorts(ports, 500*time.Millisecond) || len(ports) == 0,
			Ports:   ports,
			Desc:    image,
			Source:  "discovered",
		})
	}
	return items
}
