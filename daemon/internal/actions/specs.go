package actions

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"os/exec"
	"os/user"
	"strconv"
	"strings"

	"ai-station-desktop/daemon/internal/settings"
)

// 默认实现：生产环境用它们，测试全部替换成替身。
var (
	defaultLookPath   = exec.LookPath
	defaultRand       = io.Reader(rand.Reader)
	defaultUnitPath   = "/etc/systemd/system/ai-stationd.service"
	systemdRunDirPath = "/run/systemd/system"
	systemctlBin      = "systemctl"
)

func defaultLookupUser() (name, uid, home string, err error) {
	u, err := user.Current()
	if err != nil {
		return "", "", "", err
	}
	return u.Username, u.Uid, u.HomeDir, nil
}

// distro 只读 /etc/os-release；读不到就是「认不出」，不猜。
func (e Env) distro() Distro {
	b, err := e.ReadFile(osReleasePath)
	if err != nil {
		return Distro{}
	}
	return ParseOSRelease(b)
}

// configPath 返回要写的配置文件：daemon 启动时读的那一个。
func (e Env) configPath() string {
	if p := strings.TrimSpace(e.Cfg.Path); p != "" {
		return p
	}
	return settings.DefaultPath()
}

// hasSystemd：/run/systemd/system 存在且 PATH 里有 systemctl。
func (e Env) hasSystemd() bool {
	if _, err := e.Stat(systemdRunDirPath); err != nil {
		return false
	}
	_, err := e.LookPath(systemctlBin)
	return err == nil
}

// isLoopbackAddr 判断 "127.0.0.1:7777" / "[::1]:7777" 这类监听地址是否收敛在本机。
// 空地址按默认值（127.0.0.1）处理。
func isLoopbackAddr(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return true
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// addrPort 取当前监听的端口，默认 7777（set.listen-loopback 只换主机部分）。
func addrPort(addr string) string {
	_, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || port == "" {
		return "7777"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return "7777"
	}
	return port
}

// ---------- 三个安装动作共用同一套规划 ----------

// installPlan 的判定顺序固定：已装好 → 认得出发行版 → 有权限。
// 「已装好」排第一，是为了让真机上 install.* 因为 ok 而 available:false，
// 而不是因为 daemon 恰好不是 root。
func installPlan(bin string, pkgs ...string) func(Env) Plan {
	pkgs = fixture(pkgs...)
	return func(env Env) Plan {
		if path, err := env.LookPath(bin); err == nil && path != "" {
			return Plan{Skip: true, SkipReason: bin + " 已在 " + path + "，不需要安装"}
		}
		d := env.distro()
		if d.Family == FamilyUnknown {
			return Plan{Blocked: "不认识的发行版，请手动安装"}
		}
		if uid := env.Geteuid(); uid != 0 {
			return Plan{Blocked: "当前进程不是 root（uid " + strconv.Itoa(uid) + "）：装包需要管理员权限。" +
				"请以 root 启动 daemon，或在终端执行 " + d.manualInstall(pkgs)}
		}
		steps := d.installSteps(pkgs)
		if len(steps) == 0 {
			return Plan{Blocked: "不认识的发行版，请手动安装"}
		}
		return Plan{Steps: steps}
	}
}

// ---------- set.token ----------

func tokenPlan(env Env) Plan {
	if env.Getenv("AI_STATION_TOKEN") != "" {
		return Plan{Blocked: "token 来自环境变量 AI_STATION_TOKEN：写配置文件不会生效，请改环境变量或去掉它再跑"}
	}
	if strings.TrimSpace(env.Cfg.Token) != "" {
		return Plan{Skip: true, SkipReason: "config.json 里已经有 token（长度 " +
			strconv.Itoa(len(env.Cfg.Token)) + "），要换请先手动清空该字段"}
	}
	return Plan{Steps: []Step{{
		Title: "生成 32 字节随机 token 并原子写回 " + env.configPath(),
		Apply: applyToken,
	}}}
}

// ---------- set.listen-loopback ----------

func listenPlan(env Env) Plan {
	addr := strings.TrimSpace(env.Cfg.Addr)
	if isLoopbackAddr(addr) {
		shown := addr
		if shown == "" {
			shown = "127.0.0.1:7777（默认值）"
		}
		return Plan{Skip: true, SkipReason: "addr 已经是回环地址 " + shown + "，不需要改"}
	}
	if env.Getenv("AI_STATION_ADDR") != "" {
		return Plan{Blocked: "addr 来自环境变量 AI_STATION_ADDR：写配置文件不会生效，请改环境变量或去掉它再跑"}
	}
	return Plan{Steps: []Step{{
		Title: "把 addr 改成 127.0.0.1:" + addrPort(addr) + " 并原子写回 " + env.configPath(),
		Apply: applyListen,
	}}}
}

// ---------- enable.autostart ----------

func autostartPlan(env Env) Plan {
	if !env.hasSystemd() {
		return Plan{Blocked: "本机没有 systemd（" + systemdRunDirPath + " 不存在或没有 systemctl），注册开机自启无意义"}
	}
	if uid := env.Geteuid(); uid != 0 {
		return Plan{Blocked: "当前进程不是 root（uid " + strconv.Itoa(uid) + "）：写 " + env.UnitPath +
			" 需要管理员权限。请以 root 启动 daemon，或按 packaging/ai-stationd.service 手工安装"}
	}
	return Plan{Steps: []Step{
		{Title: "写入单元文件 " + env.UnitPath, Apply: applyUnit},
		{Title: "重新加载 systemd", Argv: fixture(systemctlBin, "daemon-reload")},
		{Title: "启用并立即启动 ai-stationd.service", Argv: fixture(systemctlBin, "enable", "--now", "ai-stationd.service")},
	}}
}

// autostartPrecheck 只在 POST 时跑：两条只读查询（参数全常量）判断「其实不用做」。
func autostartPrecheck(ctx context.Context, run Runner) (bool, string) {
	for _, args := range [][]string{
		{systemctlBin, "is-enabled", "--quiet", "ai-stationd.service"},
		{systemctlBin, "is-active", "--quiet", "ai-stationd.service"},
	} {
		if code, _, err := run(ctx, fixture(args...)); err != nil || code != 0 {
			return false, ""
		}
	}
	return true, "ai-stationd.service 已经 enabled 且 active，跳过一次重复注册"
}
