# ai-stationd 配置

> 一台机器一份配置。源码里**不含**任何个人路径、真实域名、IP 或 Token；
> 每台机器不同的东西（服务清单、自检命令、Token）一律从配置读。

## 1. 三步上手

```bash
ai-stationd --init                       # 生成 ~/.config/ai-station/{config.json,links.json}
$EDITOR ~/.config/ai-station/config.json # 填 servicesPath / selftestBin / token
ai-stationd                              # 前台启动，默认 127.0.0.1:7777
curl -s 127.0.0.1:7777/api/health
```

`--init` 不会覆盖已存在的文件（可安全重复执行）。配置里可能写 Token，文件权限固定 `0600`。

**配置位置**：`$AI_STATION_CONFIG` → `$XDG_CONFIG_HOME/ai-station/config.json` → `~/.config/ai-station/config.json`。
`--config <path>` 可临时指定。

## 2. 加载优先级

```
内置默认值  <  配置文件 JSON  <  环境变量
```

内置默认值只有通用值：`addr=127.0.0.1:7777`、`wgInterface=wg0`、`diskMounts=["/"]`、`selftestTimeout=180s`。
`servicesPath` / `selftestBin` / `token` / `allowedOrigins` 默认为空——**能力不存在就如实说没有**，不会崩、不会编。

## 3. 配置项

| 键 | 默认 | 说明 |
|---|---|---|
| `addr` | `127.0.0.1:7777` | 监听地址。对外由本机反向代理暴露时保持回环 |
| `token` | 空 | 设置后除 `/api/health` 外都要 `Authorization: Bearer <token>`；为空时**只允许回环访问** |
| `servicesPath` | 空 | 服务清单 JSON（结构见 `docs/API-CONTRACT.md` §9，模板见 `config/services.example.json`）。留空时读默认路径 `~/.config/ai-station/services.json`，界面上的「服务清单」编辑保存也写到这里 |
| `linksPath` | `~/.config/ai-station/links.json` | 快捷链接用户配置；文件不存在时回落到内置样例 |
| `wgInterface` | `wg0` | `wg show <if> dump`，需要 root 或 `CAP_NET_ADMIN` |
| `wgPeerNames` | `{}` | 公钥→设备名映射，如 `{"aB3...=":"ipad"}` |
| `selftestBin` | 空 | 自检命令（须支持 `--json`）；留空则 `/api/selftest` 返回「未配置」 |
| `selftestArgs` | `["--json"]` | 自检参数 |
| `selftestTimeout` | `180s` | 单次自检超时，Go duration 语法 |
| `diskMounts` | `["/"]` | 要展示水位的挂载点，不存在的会被跳过 |
| `allowedOrigins` | `[]` | CORS 白名单，同时是 `POST /api/actions/*` 的 `Origin` 访问控制（契约 §11）。**走本机反代 / web 预览访问界面时必须填网页的 Origin**（例如 `https://station.example.com`），否则浏览器发来的动作请求会被 403；curl 与桌面端原生请求不带 `Origin`，不受影响 |

## 4. 环境变量（覆盖配置文件，便于 systemd / 容器）

`AI_STATION_CONFIG`、`AI_STATION_ADDR`、`AI_STATION_TOKEN`、`SERVICES_JSON_PATH`、`LINKS_JSON_PATH`、
`WG_INTERFACE`、`WG_PEER_NAMES`（JSON）、`SELFTEST_BIN`、`SELFTEST_ARGS`、`SELFTEST_TIMEOUT`、
`DISK_MOUNTS`（逗号分隔）、`AI_STATION_ALLOWED_ORIGINS`（逗号分隔）。

## 5. 部署形态

### 本机反向代理（推荐）

前端默认按**同源 `/api`** 请求，所以只要让反代把 `/api/` 转给 daemon 即可，不需要 CORS、不需要改前端配置：

```nginx
location /api/ { proxy_pass http://127.0.0.1:7777; proxy_set_header Host $host; }
location /     { proxy_pass http://127.0.0.1:4190; proxy_set_header Host $host; }  # 前端静态站
```

`servicesPath` 指向你自己的清单，`token` 建议设置（反代之后来源 IP 都是回环，Token 才是第二道门）。

### systemd

见 `packaging/ai-stationd.service`：`User=` 改成实际用户；读 `wg` 状态需要 root 或 `CAP_NET_ADMIN`。

## 5.1 没有域名怎么办

不需要域名。快捷链接的地址就是普通 URL，直接用 `http://<局域网IP>:<端口>`：

- 初始模板 `config/links.example.json` 是**空分组**，不预置任何链接——预置假域名只会点开一片错误页
- 界面里点「从本机服务生成入口」，会用服务清单里带端口的服务生成 `http://<主机>:<端口>`
  （443/80 自动省略端口号），再逐个改成真实路径即可
- 只监听 `127.0.0.1` 的服务，别的设备访问不到：要么让它绑 `0.0.0.0`（并放行防火墙），
  要么由本机反代成子路径/子域，要么走 SSH 隧道

## 5.2 开箱能力（不需要配置就有的）

| 能力 | 行为 |
|---|---|
| **服务自动发现** | 没配 `servicesPath`（或文件读不到）时，自动发现 `systemctl list-units --state=running`（user + system）与 `docker ps`，条目带 `source: "discovered"`；内部单元（`systemd-*`、`dbus`、`cron` 等）已过滤 |
| **内置自检** | 没配 `selftestBin` 时跑内置四项：根分区水位 < 85%、内存水位 < 90%、SSH 存活、容器运行时存活（没装 docker 记为「跳过」） |
| **日志查看** | `GET /api/services/{id}/logs?lines=50`（上限 200）：systemd 走 `journalctl -u`，docker 走 `docker logs --tail`。**只认清单内的 id**，URL 里的字符串不会直接进命令 |
| **受控重启** | `POST /api/services/{id}/restart`：白名单 = 清单内的服务，且**禁止**重启 `ssh/sshd`、`wg-quick@*`、`wireguard`、`network*`、`systemd-networkd`、`firewalld`、`ufw`、`containerd`、`docker.socket`，也禁止 `kind: "cmd"` 条目 |
| **静态分发** | `just release-daemon` → `dist-bin/ai-stationd-linux-{amd64,arm64}`（`CGO_ENABLED=0`，零运行时依赖，约 7 MB） |

运维动作需要权限：system 单元要 root，user 单元要同一用户的会话总线；权限不足时按 `available: false` + `reason` 返回，不报 5xx。

## 5.2 用 systemd 常驻（推荐形态）

`packaging/ai-stationd.service` 的默认形态是 **「工作站主人的用户身份 + 两个环境能力」**，不是 root：

```ini
User=<你的用户>
Environment=HOME=/home/<你的用户>
Environment=XDG_RUNTIME_DIR=/run/user/<uid>
Environment=PATH=/home/<你的用户>/.local/bin:...
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW
ProtectSystem=full
```

两个实测结论决定了这套写法：

| 写法 | 自检结果 | 原因 |
|---|---|---|
| `User=root` + `ProtectSystem=strict` | 15 / 28 通过 | `/data` 变只读（自检写不了锁文件）+ root 没有用户会话总线 |
| `User=<用户>` + 环境能力 + `ProtectSystem=full` | **25 / 28** | 剩余 3 项是真实状况（报告过期、清单漏记、git 有改动） |

也就是说：**能力只给 `wg` 需要的两项，身份仍是用户**——这样 `systemctl --user`、`XDG_RUNTIME_DIR`、
自检脚本里的 `$HOME/.local/bin/*` 全都按真实环境工作。

> root 跑也行，但必须自己补 `Environment=HOME=` 和 `PATH=`，并且接受「依赖用户会话的检查会失败」。

## 5.3 WireGuard 接口（可选，界面已不用）

> 客户端**没有**设备列表页：WireGuard 的在线设备/握手，路由器的管理后台或 `wg show` 本来就能看，
> 为它单独要一份 NET_ADMIN 不值当。`/api/wireguard` 仍保留在契约里，供脚本或第三方客户端使用。

它靠 `wg show <if> dump` 读实时握手与流量，需要 **NET_ADMIN**。要用的三种跑法：

| 做法 | 命令 | 说明 |
|---|---|---|
| root（推荐） | systemd unit 里 `User=root`（`packaging/ai-stationd.service` 默认） | 最省事；守护进程本来就只读 |
| 非特权 + 环境能力 | unit 里加 `AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW` | 不给完整 root；注意环境能力会传给子进程（`wg`），这正是我们要的 |
| 临时确认 | `sudo ai-stationd --addr 127.0.0.1:7778` | 不改配置，另开端口看一次 |

没有权限时接口仍然 `200`，返回 `available:false` + `reason`，界面把设备表换成一段说明——
**不会**把「读不到」显示成「0 台设备在线」。

## 5.4 AI 工具就绪面板

客户端「总览」里有一块 **AI 工具就绪**，左栏是工作站（`GET /api/tools`），右栏是本机（Tauri 的 `scan_tools`）。

- 两侧用**同一份白名单**（19 个常见 agent CLI / 运行时 / 本地模型 / 开发工具），只跑 `<tool> --version`
- 前端不能传命令；加工具只能改代码里的 allowlist（`daemon/internal/toolchain` 与 `desktop/src-tauri/src/tools.rs`）
- **PATH 决定扫描结果**：systemd 下请在 unit 里写全 `Environment=PATH=`（尤其用 mise/nvm 的机器，
  漏了 shims 目录会出现「明明装了却显示未安装」——本机实测就踩到过）

## 6. 常见问题

| 现象 | 原因 / 处理 |
|---|---|
| `/api/services` 返回空列表 | `servicesPath` 没配或文件读不到——启动日志会打印提示 |
| `/api/selftest` 返回「未配置自检命令」 | `selftestBin` 为空，或服务里 PATH 找不到它（用绝对路径） |
| `/api/wireguard` 带 `available:false` | 非 root 读不到 wg 状态；给 `CAP_NET_ADMIN` 或用 root 跑 |
| 界面显示 MOCK | 前端没连上 daemon：同源部署检查反代，直连检查地址与 Token |
| 重启按钮是灰的 | 该服务在黑名单里（SSH / WireGuard / 网络栈），到本机终端处理 |
| 服务状态全是「未运行」 | 本机没有 systemd：`/api/services` 会带 `available:false` 说明原因 |
| 点了卡片打开是错误页 | 链接地址不可达：确认服务的监听地址（回环 vs 0.0.0.0）与端口，或改成反代后的地址 |
| 改了 `config/*.example.json` 后二进制模板没变 | 跑 `just sync-assets`（内嵌样例由 `just check` 校验一致性） |
