# API Contract — `ai-stationd` ⇄ `AI Station Desktop`

> 前后端唯一真源。所有接口默认返回 `application/json; charset=utf-8`。
> 除 `/api/health` 外，若服务端设置了环境变量 `AI_STATION_TOKEN`，请求头必须携带 `Authorization: Bearer <token>`。

---

## 1. `GET /api/health`
轻量探活（无需鉴权）。
```json
{
  "ok": true,
  "version": "0.1.0",
  "hostname": "workstation",
  "uptimeSec": 208800
}
```

## 2. `GET /api/overview`
驾驶舱聚合数据（硬件水位 + 汇总计数）。
```json
{
  "hostname": "workstation",
  "uptimeSec": 208800,
  "cpu": { "model": "Xeon E5-2673 v3", "cores": 24, "load1": 0.23, "usagePct": 4.2 },
  "memory": { "totalBytes": 66571993088, "usedBytes": 11811160064, "usedPct": 17.7 },
  "disks": [
    { "mount": "/", "totalBytes": 126701535232, "usedBytes": 69793218560, "usedPct": 57.0 },
    { "mount": "/data", "totalBytes": 1932735283200, "usedBytes": 73014444032, "usedPct": 4.0 }
  ],
  "summary": { "servicesTotal": 17, "servicesHealthy": 17, "selftestPassed": 28, "selftestTotal": 28 }
}
```

## 3. `GET /api/services`
读取配置项 `servicesPath`（或环境变量 `SERVICES_JSON_PATH`）指向的清单并探测实时状态；未配置时读默认路径 `~/.config/ai-station/services.json`（与 §9 同一个文件）。

- 未配置清单或文件读不到时，自动发现本机 `systemd`（user / system）与 `docker ps` 服务兜底（`source: "discovered"`）。
- 每项带 `source` 字段：`inventory`（用户清单）/ `discovered`（自动发现）。
- 探活能力缺失（例如没有 `systemctl`）时仍然 `200`，用 `available: false` + `reason` 说明。
- 条目在清单里声明了 `probe` 时，额外带 `probe` 结论（`ok` 为 `false` 时 `error` 给一句能直接展示的中文）；此时 `probeOk` 以探针结论为准，`active` 仍只表示 systemd / docker 单元状态（`kind: "cmd"` 没有单元，恒为 `false`）。
- 探针结论与条目状态共用同一个缓存（`CacheTTL`），不会每次请求都真打一遍。
```json
{
  "items": [
    {
      "id": "orca-serve",
      "kind": "user",
      "unit": "orca-serve",
      "active": true,
      "probeOk": true,
      "ports": [6768],
      "desc": "Orca headless runtime",
      "probe": { "type": "http", "ok": true, "ms": 12, "error": "" }
    }
  ]
}
```

## 4. `GET /api/wireguard`
解析 `wg show wg0`（**严禁返回任何私钥字段**）。
```json
{
  "interface": "wg0",
  "listenPort": 51820,
  "peers": [
    {
      "name": "ipad",
      "allowedIp": "10.0.0.3/32",
      "endpoint": "x.x.x.x:63879",
      "latestHandshakeSec": 120,
      "rxBytes": 102400,
      "txBytes": 512000,
      "online": true
    }
  ]
}
```

## 5. `GET /api/selftest` & `POST /api/selftest/run`
读取最近一次或触发重新执行配置项 `selftestBin`（默认参数 `--json`）。

- **未配置 `selftestBin` 时执行内置检查**（磁盘水位 < 85%、内存水位 < 90%、SSH 存活、容器运行时存活），仍返回同一结构。
- 「跳过」类用例 `ok: false` 且 `detail` 以 `跳过` 开头，同时计入 `skipped`；`passed + failed + skipped == len(cases)`。
- 连内置检查都无法判定时（无 `/proc`、无 `systemctl`）返回 `available: false` + `reason`，不返回 5xx。
```json
{
  "ranAt": "2026-12-05T22:37:00+08:00",
  "passed": 28,
  "failed": 0,
  "skipped": 0,
  "cases": [
    { "name": "知识库真能查到", "ok": true, "detail": "health ok + find 命中 2 条" }
  ]
}
```

## 6. `GET /api/links` & `PUT /api/links`
读写用户自定义的「常用网页快捷启动台」配置（格式与 `config/links.example.json` 完全一致）。
- `GET /api/links`：返回 `{ "groups": [...] }`，用户配置（`linksPath`）不存在时返回编译进二进制的内置样例（与 `config/links.example.json` 一致，由 `just check` 校验）。
- `PUT /api/links`：校验 JSON 结构合法后原子写盘并返回更新后的内容。

## 7. 通用降级与受控运维接口（产品通用性补充）
- **可选模块降级字段**：`/api/wireguard` 与 `/api/selftest` 顶层支持 `"available": true|false` 与可选 `"reason"`；宿主机未安装对应组件时返回 `200` + `available: false`，不返回 5xx。
- **`GET /api/services/{id}/logs?lines=50`**：返回白名单服务的最近 N 行日志（上限 200 行）：
  ```json
  { "id": "orca-serve", "lines": ["..."] }
  ```
- **`POST /api/services/{id}/restart`**：仅允许重启白名单内服务（禁止重启 `sshd` / `wireguard` 等关键网络通道），返回 `{ "ok": true, "id": "..." }`。

## 8. `GET /api/tools`
这台机器上 AI 工具的就绪情况（**固定白名单**，只执行 `<tool> --version`，不接受任何调用方参数）。
```json
{
  "available": true,
  "items": [
    { "id": "claude", "name": "Claude Code", "category": "agent", "installed": true, "version": "2.1.335 (Claude Code)", "path": "/usr/local/bin/claude" },
    { "id": "aider", "name": "aider", "category": "agent", "installed": false, "hint": "pipx install aider-chat" }
  ]
}
```
- `category`：`agent` / `runtime` / `localmodel` / `dev`
- 结果缓存 60 秒；`installed` 只看 `PATH` 能否找到，版本取不到只填 `note`，不改结论
- **daemon 的 PATH 决定结果**：非 systemd 前台启动时用的是当前 shell 的 PATH，systemd 下用 unit 里的 `Environment=PATH=`

## 9. `GET /api/manifest` & `PUT /api/manifest`
在界面上声明「我要监控什么」：读、写服务清单（与 `/api/services` 读的是同一个文件）。
清单里**只允许** `http` / `tcp` 两类探针，daemon 不执行任何命令。

**清单条目只有六个字段，形状只有一份真源**（与 `config/services.example.json` 一致；`/api/services` 只暴露端口数字，`bind` 只存在于清单里）：
```json
{
  "id": "reverse-proxy",
  "kind": "system",
  "unit": "caddy",
  "ports": [{ "port": 443, "bind": "lan" }],
  "desc": "反向代理 / 泛域名 HTTPS",
  "probe": { "type": "http", "url": "http://127.0.0.1:2019/config/",
             "expect": { "status": 200, "bodyContains": "", "maxMs": 800 }, "timeoutMs": 1500 }
}
```
- `ports` 保留两种写法：`22` 与 `{"port":22,"bind":"lan"}`；写回时**原样保留 bind**。
- `probe` 整体可缺省（= 该项没有自定义探针，沿用单元状态 + 端口探活）。
- **读侧宽容、写侧严格**：旧清单里的 `probe` 是 shell 字符串，或对象里 `type` 不是 `http`/`tcp`（例如 `{"cmd": "…"}`），**读取时视为无探针**（不报错、不执行、不影响其它条目），保存后该字段消失；而 `PUT` 里显式传 `{"type": "cmd"}` 仍然 400。
- 不存在 `name` / `port` / `group` / `note` 这类别名字段。

### `GET /api/manifest`
```json
{
  "source": "file",
  "path": "/home/u/.config/ai-station/services.json",
  "readOnly": false,
  "services": [
    {
      "id": "orca",
      "kind": "system",
      "unit": "orca.service",
      "ports": [7777],
      "desc": "编排入口",
      "probe": { "type": "http", "url": "http://127.0.0.1:7777/api/health",
                 "expect": { "status": 200, "bodyContains": "", "maxMs": 1500 }, "timeoutMs": 2000 }
    }
  ]
}
```
- `source`：`file`（读到了清单文件）/ `discovered`（没有可读清单，`services` 是本机自动发现的结果，可以直接编辑后保存）。
  自动发现的 id 会先规整成合法形态（小写、非法字符换 `-`、重名加 `-2`/`-3`、`desc` 按 rune 截到 80、端口只取前 8 个），所以 `discovered` 的条目原样回灌 `PUT` 也是 `200`。
- `path`：将写入的路径。配置了 `servicesPath` 就是它；否则是默认路径 `~/.config/ai-station/services.json`（绝对路径展开后）。
- `readOnly`：目标目录当前不可写时为 `true`，界面应禁用保存并给出提示。
- `services[].ports` 缺省为 `[]`（不返回 `null`）。

### `PUT /api/manifest`
请求体只有 `services`（上限 256 KiB，超限 400）：
```json
{ "services": [ { "id": "orca", "kind": "system", "unit": "orca.service", "ports": [7777], "desc": "编排入口",
                  "probe": { "type": "tcp", "hostPort": "127.0.0.1:7777" } } ] }
```
成功 `200`：
```json
{ "ok": true, "path": "/home/u/.config/ai-station/services.json", "count": 3, "backup": "/home/u/.config/ai-station/services.json.bak" }
```
- **原子写**：同目录临时文件 → `fsync` → `rename`；写前把旧文件复制成 `<path>.bak`（只保留一份，覆盖），旧文件不存在时 `backup` 为 `""`。
- **写完立即生效**：清空探活缓存并重读清单，不需要重启 daemon；`GET /api/services` 下一次请求就是新清单。
- 校验失败 `400`，`field` 是 JSONPath 风格的字段位置，前端直接标在对应输入框上：
  ```json
  { "error": "第 2 条的服务 id 重复：orca（与第 1 条相同）", "field": "services[1].id" }
  ```
- 写盘失败（目录不可写、磁盘满）返回 `500`，`error` 是中文说明。

### 校验规则（逐条返回第一个错误）
| 字段 | 规则 |
| --- | --- |
| `services` | 1..200 条 |
| `services[i].id` | 匹配 `^[a-z0-9][a-z0-9._-]{0,63}$`，全清单唯一 |
| `services[i].kind` | `system` / `user` / `docker` / `cmd` |
| `services[i].unit` | 非空，≤ 200 字符（`kind=docker` 时是容器名） |
| `services[i].desc` | 可空，≤ 80 字符（空则由前端显示 id） |
| `services[i].ports` | 0..8 个元素；每个是 1..65535 的整数，或 `{"port":1..65535,"bind":"lan"\|"local"\|"public"}`（`bind` 可选，其它值拒绝） |
| `services[i].probe.type` | 只能是 `http` / `tcp`；`cmd` 或任何其它值一律 400（不会退化成执行命令） |
| `services[i].probe.timeoutMs` | 500..10000，缺省 2000 |
| `probe.url`（http） | 必须以 `http://` 或 `https://` 开头，且能被解析出主机名 |
| `probe.hostPort`（tcp） | 必须是 `host:port`，端口 1..65535 |
| `probe.expect.status` | 可选，100..599 |
| `probe.expect.bodyContains` | 可选，≤ 200 字符，仅 http |
| `probe.expect.maxMs` | 可选，0..`timeoutMs` |

### 探针执行口径
- http：一次 `GET`，最多跟随 1 次重定向，响应体只读前 64 KiB；`expect.status` / `expect.bodyContains` / `expect.maxMs` 任一不满足即判失败。
- tcp：`host:port` 建连，连上即成功。
- 失败原因一律人话中文：`探针超时：… 没有响应` / `状态码 502 不等于期望的 200` / `连接被拒：… 没有在监听` / `响应体里没有「…」` / `耗时 3000ms 超过上限 1500ms`。
- 探针只打本机或局域网，不走 `http_proxy` 等环境代理。
- 重启黑名单不变：清单里可以写 `ssh` / `wireguard` 这类条目，只是不允许从界面重启（见 §7）。

## 10. `GET /api/doctor`
**就绪度体检**：回答「要把这台工作站装好配好，还差什么」。与 §5 的 `/api/selftest` 分工不同，不许合并：

- `/api/selftest` 断言**现在是否正常**（磁盘水位、SSH 存活…），结论是 OK / FAIL；
- `/api/doctor` 逐项说明**装了没 / 配了没 / 会不会出问题**，每一项都给出「怎么补」的一句话；能一条命令补上的再附上命令。

**硬边界**：只读，且**不产生任何子进程**。只读文件、`/proc`、系统状态与 `PATH`；`agent-cli` 那一条也只读 `/api/tools` 白名单扫描的缓存——那套扫描会执行固定参数的 `--version`，属于 `/api/tools` 的既有能力，**doctor 绝不触发它**。**daemon 不执行 `fix.command`**，它只是给用户复制的文本。

```json
{
  "generatedAt": "2026-12-06T21:04:11+08:00",
  "platform": {
    "os": "linux", "distro": "Ubuntu 24.04", "kernel": "6.12.1",
    "arch": "amd64", "systemd": true, "container": false, "wsl": false,
    "user": "ubuntu", "isRoot": false
  },
  "summary": { "ok": 10, "warn": 2, "fail": 1, "skip": 1, "ready": false },
  "checks": [
    {
      "id": "token",
      "group": "config",
      "title": "访问令牌（跨机访问必需）",
      "status": "fail",
      "detail": "监听 0.0.0.0:7777 且没有设置 token：daemon 只看来源 IP，同网段直连会被挡成 403；但前面挂了本机反向代理时来源就是回环、会被放行，对外等于零鉴权。设 token，或改回 127.0.0.1 监听",
      "fix": { "summary": "生成一个随机令牌写进 config.json 的 token 字段，然后重启 daemon",
               "command": "head -c16 /dev/urandom | base64" }
    }
  ]
}
```

### 字段口径
- `status` ∈ `ok` | `warn` | `fail` | `skip`；判定只有这三条，互斥且合起来覆盖下面 14 条的全部情形：
  - `skip` = **本机不存在这个前提**（非 Linux 系统、没有 systemd、没装 docker、没配 `selftestBin`、工具扫描还没跑过）：**必须有 `detail` 解释**，不算就绪度缺口；
  - `warn` = **系统能用，但不符合建议**——前提存在却跑得不理想（在容器里、在 WSL 里、以 root 跑、监听所有网卡），**或**可选 / 有兜底的依赖与配置缺失（node / git 没装、一个 AI agent 都没装、`servicesPath` 未配但能自动发现、清单解析成功但 0 条）；
  - `fail` = **必需前提缺失或配置指向的东西坏了**（curl 与 wget 都没有、清单读不出或不是合法 JSON、`selftestBin` 指向的命令不存在或不可执行），**或会造成数据不安全**（监听非回环且无 token）；
  - `ok` = 已达要求。
- `group` ∈ `platform` | `deps` | `config`，前端按这三组显示，组内按下面的固定顺序。
- `fix` 可缺省（`ok` / `skip` 通常没有）。给了 `fix` 就一定有 `summary`；`command` 可缺省，表示「没有一条命令能代劳，只能人工改配置」，前端不要渲染空代码框。
- `fix.command` 必须是**一行能直接粘进终端**的命令：Debian 系给 `apt-get`、Arch 给 `pacman`、Fedora 给 `dnf`；探测不到发行版、或只有一句说明（例如「见官方文档」）时**只给 `summary`**，绝不把中文说明塞进 `command`。
- `fix.command` 含 `sudo` 时，`summary` 必须点明量级（「需要管理员权限，会修改系统」）。
- `summary` 是四个状态的计数；`ready = (fail == 0 && warn == 0)`。有 `warn` 无 `fail` 时前端可以显示「能用，建议改进」。
- 探测不到的字段留空字符串或 `false`（例如非 Linux 上的 `kernel`），不编造。
- 结果缓存 **10 秒**（探测成本与 `/api/tools` 的 60 秒、`/api/services` 的 3 秒不同），缓存期内连续请求不再重新探测。配置项（`token` / `addr` / `servicesPath`…）由 daemon 启动时读一次，**改配置要重启 daemon**，与 10 秒缓存无关。

### 14 条检查（id 固定，v1 不增不减）

| # | group | id | 达到要求 | 不满足 |
| --- | --- | --- | --- | --- |
| 1 | platform | `os` | Linux | 非 Linux → `skip`：本机不是 Linux，守护进程不适用（桌面端可用本机模式） |
| 2 | platform | `systemd` | `/run/systemd/system` 存在且能查到 `systemctl` | 任一缺失 → `skip`：本机没有 systemd 这个前提，服务状态不可判定（容器/Alpine 常见），改由端口探针判定；在容器里不教装 systemd（建议把 daemon 跑在宿主机上） |
| 3 | platform | `container` | 不在容器里 | 在容器里（`/.dockerenv` 或 `/proc/1/cgroup` 命中 `docker`/`lxc`/`kubepods`）→ `warn`，说明哪些能力降级 |
| 4 | platform | `wsl` | 不是 WSL | `/proc/version` 含 `microsoft` → `warn`：WSL 里 systemd 要额外开启 |
| 5 | platform | `runtime-user` | 非 root | root → `warn`（按 `packaging/ai-stationd.service` 用工作站用户 + 两个 ambient caps） |
| 6 | deps | `curl` | `PATH` 里有 `curl`（或 `wget` 兜底） | 两者都没有 → `fail` |
| 7 | deps | `docker` | `PATH` 里有 `docker` | 没有 → `skip`：不用容器就没有这个前提（不是所有人用 docker） |
| 8 | deps | `node` | `PATH` 里有 `node` | 没有 → `warn`：可选依赖缺失（大多数 AI agent CLI 靠 npm 装） |
| 9 | deps | `git` | `PATH` 里有 `git` | 没有 → `warn`：可选依赖缺失（agent 拉仓库、看 diff 要用） |
| 10 | deps | `agent-cli` | 至少装了一个 AI agent CLI | 一个都没装 → `warn`，`fix` 给最常用那条的安装命令（只有真像命令的 hint 才进 `command`）；`detail` 只给计数与一句话，**不重复** §8 的完整列表；只读 `/api/tools` 的扫描缓存，没有缓存 → `skip`「还没有工具扫描结果，稍后重试」，绝不自己跑 `--version` |
| 11 | config | `token` | 有 token（无论监听地址）→ `ok` | 回环 + 无 token → **`warn`**：直连安全，但挂了反向代理 / Docker 网桥 / 内网穿透后来源 IP 都是回环，token 是唯一一道门；非回环 + 无 token → **`fail`**：直连会被挡成 403，但只要本机反代一转就是对外零鉴权 |
| 12 | config | `listen-addr` | 回环地址（默认 `127.0.0.1:7777`） | `0.0.0.0` / `::`（或其它非回环地址）→ `warn`：只应在前置了反代或内网防火墙时这样开 |
| 13 | config | `services` | 配置了 `servicesPath` 且能解析出 > 0 条 | 未配置 / 文件不存在 → `warn`：可选配置缺失，会自动发现兜底（但用户可能以为配了）；文件读不出或不是合法 JSON → `fail`：配置坏了，退回自动发现、配的条目等于没生效；能解析但 0 条 → `warn`：清单是空的，等于没配 |
| 14 | config | `selftest` | 配置了 `selftestBin` 且文件存在、可执行 | 未配置 → `skip`（走内置四项：磁盘水位、内存水位、SSH 存活、容器运行时）；配置了但文件不存在/不可执行 → `fail` |

这张表就是三条判据的完整实例化（没有第四种语义）：每一条的「不满足」列都能归到 `skip`（本机无此前提）、`warn`（能用但不合建议 / 可选依赖缺失）或 `fail`（必需前提缺失 / 配置坏了 / 数据不安全）之一。

不确定就不编：探测不到的字段留空；判定不了的项按上面的 `skip` / `warn` 口径写明原因，不猜、不假装通过。

## 11. `GET /api/actions` & `POST /api/actions/{id}/run`
**受控执行面**：把「这台工作站还差什么」（§10 体检）变成一次点击能补上的动作。

这个仓第一次允许 daemon 改系统，所以接口的形状由安全边界决定，而不是由方便决定：

- **`argv` 全部编译进二进制**。调用方唯一能影响的输入是 URL 里的动作 id，且只做**枚举查表**；查不到就 `404`。不拼接、不接受参数、不读调用方给的环境变量。
- **不走 shell**：只用 `exec.CommandContext(name, args...)`，没有 `sh -c`，没有字符串拼接再执行。
- **需要 root 的动作只接受本机来源**：`r.RemoteAddr` 解析后必须是回环地址，**且**不带任何反向代理头（`X-Forwarded-For` / `X-Real-IP` / `Forwarded`）——反代转发进来时来源永远是回环，只看 IP 等于没看。远程一律 `403`，`detail` 说明原因。界面必须二次确认后才发这个请求。
- **同一时刻只有一个动作在跑**，第二个请求 `409`；总时长上限 **120 秒**，单步独立超时 **90 秒**；每步输出只保留**尾部 8 KiB**。
- **每个动作都必须有一条 `verifyCheckId`，且该 id 必须存在于 §10 的 14 条检查里**；daemon 启动时断言，对不上直接起不来（`log.Fatalf`），不靠人记得。
- **零第三方依赖**：只用标准库。

### `GET /api/actions`
```json
{
  "running": null,
  "actions": [
    {
      "id": "install.node",
      "title": "安装 Node.js",
      "summary": "大多数 AI agent CLI 靠 npm 分发，装完这条才能继续装 agent",
      "group": "deps",
      "needsRoot": true,
      "undoable": false,
      "requiresRestart": false,
      "dependsOn": [],
      "verifyCheckId": "node",
      "available": true,
      "blockedReason": ""
    }
  ]
}
```
- `running` 非 `null` 时是 `{ "id": "install.node", "startedAt": "2026-12-06T21:04:11+08:00" }`，前端据此禁用所有按钮。
- `group` ∈ `deps` | `config`；`dependsOn` 在 v1 恒为 `[]`（字段保留给后续版本，前端不要依赖它非空）。
- **这个接口不产生子进程**：`available` 的推导只读 `PATH`、配置文件与 `last doctor 缓存`。

### 可用性推导（`available` / `blockedReason`）
判定顺序固定，第一个命中的就是 `blockedReason`：

| # | 条件 | `available` | `blockedReason`（人话） |
| --- | --- | --- | --- |
| 1 | 计划判定「本机不该跑」 | `false` | 认不出发行版 → `不认识的发行版，请手动安装`；进程不是 root → 说明权限并给出可手工执行的命令；没有 systemd → 说明缺前提 |
| 2 | 计划判定「已经做好了」 | `false` | 已装好 / 已有 token / 已是回环地址 / 单元已注册 |
| 3 | 体检结论 | 见下 | 已经是 ok、体检里这项不适用… |
| 4 | 其余 | `true` | `""` |

体检那一层按动作性质分两种（`availableWhen`）：

- `check-missing`（`install.*` / `set.*`）：**该检查是 `warn` 或 `fail` 才 `true`**——已经 `ok` 的动作不必再跑；检查是 `skip` 则此路不通。
- `check-present`（`enable.autostart`）：**该检查是 `ok` 才 `true`**——它消费的是「有没有 systemd」这个前提，而不是「已经注册好了」。是否已经 enabled/active 在 `POST` 时判定（见「幂等」）。

### `POST /api/actions/{id}/run`
请求体只有 `{"confirm": true}`：没有 `confirm: true` → `400`（原样只认这一个字段，其它字段一律忽略）。

成功或执行过（`200`）：
```json
{
  "id": "install.node",
  "ok": true,
  "skipped": false,
  "startedAt": "2026-12-06T21:04:11+08:00",
  "finishedAt": "2026-12-06T21:04:19+08:00",
  "steps": [
    { "title": "更新包索引", "argv": ["apt-get","update"], "exitCode": 0, "durationMs": 1830,
      "output": "…尾部 8 KiB…", "truncated": false },
    { "title": "安装 nodejs npm", "argv": ["apt-get","install","-y","nodejs","npm"],
      "exitCode": 0, "durationMs": 4210, "output": "…", "truncated": true }
  ],
  "verify": { "checkId": "node", "status": "ok", "detail": "node 可用：/usr/bin/node" }
}
```
- **失败也是 `200`**：`ok: false`，`error` 一句人话，`steps` 如实给出哪一步失败、`exitCode`、`output` 尾部；失败之后不再跑后面的步骤，也不回填 `verify`。
- **`argv` 为空数组**表示这一步不是子进程，而是 daemon 自己做的文件操作（写 `config.json`、写 systemd 单元）；此时 `output` 里说明它做了什么。它们同样计入 `steps`，不假装是命令。
- `truncated: true` 表示这一步的输出超过 8 KiB，`output` 只保留尾部。
- 成功后**自动重跑对应体检并回填 `verify`**，用户不用再点一次体检。`verify.status` 取值同 §10（`ok` / `warn` / `fail` / `skip`），`detail` 是那条检查的解释；改了配置的动作会追加「配置文件已写盘，daemon 重启后生效」。

状态码（判定顺序就是这个顺序）：

| 码 | 含义 | 说明 |
| --- | --- | --- |
| `404` | 没有这个 id | 枚举查表；`../../etc/passwd`、`install.node;rm -rf /`、`$(whoami)`、空串等一律到此为止，不产生任何执行 |
| `400` | 缺 `confirm: true` | 请求体不合法 |
| `403` | 远程触发 `needsRoot` 动作 | 带代理头也算远程；`detail` 说明来源与原因 |
| `409` | 已有动作在跑 / 动作现在不能执行 | 并发只允许一个；发行版不认识、进程不是 root、缺前提也归到这里，`detail` 给人话 |
| `200` | 执行过（含 `ok: false`） | 执行过的事实要如实返回 |

错误体统一是 `{"error": "一句话", "detail": "为什么，怎么办"}`。

### 六个动作（v1 就这六个，id 固定）

| id | 干什么 | `needsRoot` | 幂等判定（已做好就不执行） | `verifyCheckId` | `requiresRestart` |
|---|---|---|---|---|---|
| `install.curl` | 装 curl | 是 | `LookPath("curl")` 已有 → 跳过 | `curl` | 否 |
| `install.node` | 装 Node.js + npm | 是 | `LookPath("node")` 已有 → 跳过 | `node` | 否 |
| `install.git` | 装 git | 是 | `LookPath("git")` 已有 → 跳过 | `git` | 否 |
| `set.token` | 生成 32 字节随机 token 写进 `config.json` | 否 | 已有非空 token → 跳过 | `token` | **是** |
| `set.listen-loopback` | 把 `addr` 改回 `127.0.0.1:<原端口>` | 否 | 已是回环 → 跳过 | `listen-addr` | **是** |
| `enable.autostart` | 注册 systemd 单元并 `enable --now` | 是 | 已 enabled 且 active → 跳过 | `systemd` | 否 |

- 幂等命中时返回 `200` + `ok: true` + `"skipped": true` + `skipReason`，`steps` 为空数组：**跳过就是跳过，不假装执行过**，也不写审计日志。
- `install.*` 的判定顺序是「已装好 → 认得出发行版 → 有权限」，所以真机上已经装好的依赖会显示「已是 ok，不用再跑」，而不是「进程没有权限」。
- `set.token`：读现有 `config.json` 的全部字段 → 只改 `token` → 原子写（同目录临时文件 → `fsync` → `rename`）→ **保留权限位**（新建文件 `0600`）。token 是 32 字节随机数的十六进制（64 位），**响应、步骤输出、审计日志里都不出现它**。`AI_STATION_TOKEN` 环境变量存在时该动作 `available: false`（改文件不会生效）。
- `set.listen-loopback`：保留原端口，只把主机部分换成 `127.0.0.1`；原 `addr` 解析不出端口时用 `7777`。`AI_STATION_ADDR` 环境变量存在时同理不可用。
- `enable.autostart`：单元内容来自 `packaging/ai-stationd.service`（`daemon/internal/actions/assets/` 里是同一内容的副本，`go test` 会比对两边），按**运行 daemon 的那个用户**填好 `User` / `Group` / `UID` / `HOME` / `PATH` 后写入 `/etc/systemd/system/ai-stationd.service`，再 `systemctl daemon-reload`、`systemctl enable --now ai-stationd.service`。没有 systemd（`/run/systemd/system` 不存在或没有 `systemctl`）时 `available: false`，不猜。
- **daemon 从不自己提权**：`needsRoot` 的动作要求 daemon 本身以 root 运行，否则 `available: false` + 「当前进程不是 root」并给出可以手工粘贴的命令。不做 `sudo`，不做 setuid。

### 装包命令按发行版分派（只认三种）
读 `/etc/os-release` 的 `ID` 与 `ID_LIKE`：

| 族 | 判据（`ID` 或 `ID_LIKE` 命中） | 命令（argv，全部常量） |
| --- | --- | --- |
| Debian 系 | `debian` `ubuntu` `linuxmint` `raspbian` `pop` `elementary` `kali` `deepin` `devuan` `neon` | 先 `apt-get update`，再 `apt-get install -y <pkg…>` |
| Arch 系 | `arch` `archlinux` `manjaro` `endeavouros` `omarchy` `garuda` `cachyos` | `pacman -S --noconfirm <pkg…>` |
| Fedora/RHEL 系 | `fedora` `rhel` `centos` `rocky` `almalinux` `ol` `amzn` `nobara` | `dnf install -y <pkg…>` |
| 认不出来 | 其它一切（Alpine…）/ 读不到 `/etc/os-release` | `available: false` + `不认识的发行版，请手动安装`，**绝不瞎猜命令** |

子进程只继承 daemon 自己的环境（系统命令需要 `PATH`），额外固定注入 `DEBIAN_FRONTEND=noninteractive` 让 apt 不弹交互；调用方无法注入任何环境变量。

### 审计与可观测
- 每次**真的执行了**的动作追加一行到 `<配置目录>/actions.log`（`0600`），五列制表符分隔：
  `时间(RFC3339) \t id \t 来源(RemoteAddr) \t ok \t 耗时`。
- **不记录 token，不记录命令输出**（可能含敏感信息）：输出只回给本次调用方。
- 幂等跳过、`404/400/403/409` 都不写审计（没有执行）。
- 动作目录与进度是内存状态：daemon 重启后 `running` 回到 `null`，不做持久化。

### 与 §10 的分工
- `/api/doctor` 回答「这台机器**现在**什么状态」，配置项由 daemon 启动时读一次，改配置要重启；
- 动作的 `verify` 回答「我**刚才那一下**改对了吗」，改了配置的动作按**磁盘上的新配置**跑一遍体检（用一次性 checker），所以 `verify.status` 可能比同时刻的 `/api/doctor` 更「绿」——这是有意的，两边各自的语义都写在这里。
