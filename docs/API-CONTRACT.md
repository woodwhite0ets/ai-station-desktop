# API Contract — `ai-stationd` ⇄ `AI Station Desktop`

> 前后端唯一真源。所有接口默认返回 `application/json; charset=utf-8`。
> 除 `/api/health` 外，若服务端设置了环境变量 `AI_STATION_TOKEN`，请求头必须携带 `Authorization: Bearer <token>`。
>
> 鉴权失败一律 `401`，但**文案必须分两句**（合并成一句就分不清「没带」还是「带错了」，排查时绕）：
> - 请求头里没有 `Bearer`（压根没带）：``{"error":"这个接口需要 Bearer Token（请求头 `Authorization: Bearer <token>`）"}``
> - 带了 `Bearer` 但与配置的 token 不匹配：``{"error":"Bearer Token 无效"}``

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
- **`POST /api/services/{id}/restart`**：仅允许重启白名单内服务（禁止重启 `sshd` / `wireguard` 等关键网络通道），返回 `{ "ok": true, "id": "..." }`。所有非 GET/HEAD 请求都要过 §12 的跨站守卫。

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
请求体只有 `services`（上限 256 KiB，超限 400）；请求必须过 §12 的跨站守卫（JSON + 同源）：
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

**硬边界**：只读。只读文件、`/proc`、系统状态与 `PATH`；`agent-cli` 那一条只读 `/api/tools` 白名单扫描的缓存——那套扫描会执行固定参数的 `--version`，属于 `/api/tools` 的既有能力，**doctor 不触发它**。**daemon 不执行 `fix.command`**，它只是给用户复制的文本。

**唯一的子进程例外是第 15 条 `sudo-rule`**：它执行 `sudo -n -l`（只读列举自己的 sudo 权限、参数固定、3 秒超时），用来判断用户装的那份提权规则是否生效、是否比需要的更宽。除此之外 doctor 一个子进程都不产生。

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
- `status` ∈ `ok` | `warn` | `fail` | `skip`；判定只有这三条，互斥且合起来覆盖下面 15 条的全部情形：
  - `skip` = **本机不存在这个前提**（非 Linux 系统、没有 systemd、没装 docker、没配 `selftestBin`、工具扫描还没跑过）：**必须有 `detail` 解释**，不算就绪度缺口；
  - `warn` = **系统能用，但不符合建议**——前提存在却跑得不理想（在容器里、在 WSL 里、以 root 跑、监听所有网卡），**或**可选 / 有兜底的依赖与配置缺失（node / git 没装、一个 AI agent 都没装、`servicesPath` 未配但能自动发现、清单解析成功但 0 条）；
  - `fail` = **必需前提缺失或配置指向的东西坏了**（curl 与 wget 都没有、清单读不出或不是合法 JSON、`selftestBin` 指向的命令不存在或不可执行），**或会造成数据不安全**（监听非回环且无 token）；
  - `ok` = 已达要求。
- `group` ∈ `platform` | `deps` | `config`，前端按这三组显示，组内按下面的固定顺序。
- `code`（可选，程序用）：目前只有 `sudo-rule` 给——`installed`（已装且与当前生成一致）/ `wider`（比需要的更宽）/ `stale`（文件在但内容不一致或没生效）/ `missing`（没装或生成不出来）。动作目录据此决定「需要 root 的动作」能不能亮。
- `fix` 可缺省（`ok` / `skip` 通常没有）。给了 `fix` 就一定有 `summary`；`command` 可缺省，表示「没有一条命令能代劳，只能人工改配置」，前端不要渲染空代码框。
- `fix.command` 必须是**一行能直接粘进终端**的命令：Debian 系给 `apt-get`、Arch 给 `pacman`、Fedora 给 `dnf`；探测不到发行版、或只有一句说明（例如「见官方文档」）时**只给 `summary`**，绝不把中文说明塞进 `command`。
- `fix.command` 含 `sudo` 时，`summary` 必须点明量级（「需要管理员权限，会修改系统」）。
- `summary` 是四个状态的计数；`ready = (fail == 0 && warn == 0)`。有 `warn` 无 `fail` 时前端可以显示「能用，建议改进」。
- 探测不到的字段留空字符串或 `false`（例如非 Linux 上的 `kernel`），不编造。
- 结果缓存 **10 秒**（探测成本与 `/api/tools` 的 60 秒、`/api/services` 的 3 秒不同），缓存期内连续请求不再重新探测。配置项（`token` / `addr` / `servicesPath`…）由 daemon 启动时读一次，**改配置要重启 daemon**，与 10 秒缓存无关。

### 15 条检查（id 固定，v1 不增不减）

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
| 15 | config | `sudo-rule` | 用户装了提权规则（`/etc/sudoers.d/ai-stationd`），`sudo -n -l` 里只有那几条固定命令，且与当前生成的一致 | 没装 → `skip`（没装不是故障，只是「不能一键」）+ `code: missing`；**本机本来就有 `NOPASSWD: ALL`（整机免密）→ `skip` + `code: wider`**（本前提不存在，且这条按建议做也消不掉，所以不压 `ready`）；规则更宽但**不是**整机 `ALL`（通配覆盖了我们的命令 / 多出别的免密条目）→ `warn` + `code: wider` + `fix`，`detail` 列出多出来的部分；规则文件在但内容与当前生成的不同、或 `sudo -n -l` 里看不到生效规则 → `warn` + `code: stale` + `fix`；生成不出规则 → `skip` + `code: missing` |

这张表就是三条判据的完整实例化（没有第四种语义）：每一条的「不满足」列都能归到 `skip`（本机无此前提）、`warn`（能用但不合建议 / 可选依赖缺失）或 `fail`（必需前提缺失 / 配置坏了 / 数据不安全）之一。

不确定就不编：探测不到的字段留空；判定不了的项按上面的 `skip` / `warn` 口径写明原因，不猜、不假装通过。

## 11. `GET /api/actions` & `POST /api/actions/{id}/run`
**受控执行面**：把「这台工作站还差什么」（§10 体检）变成一次点击能补上的动作。

这个仓第一次允许 daemon 改系统，所以接口的形状由安全边界决定，而不是由方便决定：

- **`argv` 全部编译进二进制**。调用方唯一能影响的输入是 URL 里的动作 id，且只做**枚举查表**；查不到就 `404`。不拼接、不接受参数、不读调用方给的环境变量。
- **不走 shell**：只用 `exec.CommandContext(name, args...)`，没有 `sh -c`，没有字符串拼接再执行。
- **只接受 JSON 请求体 + 同源来源**：三层一起生效（见下面「跨站防护」），任意网页的简单请求到此为止。
- **需要 root 的动作只接受本机来源**：`r.RemoteAddr` 解析后必须是回环地址，**且**没有任何反向代理头（`X-Forwarded-For` / `X-Real-IP` / `Forwarded` / `X-Client-IP` / `True-Client-IP`）。判据只看**有没有这个头**，不看值：多值、空值、纯空白都算「经代理转发」。远程一律 `403`，`detail` 说明原因。界面必须二次确认后才发这个请求。
- **同一时刻只有一个动作在跑**，第二个请求 `409`。
- **时间预算**：总预算 **300 秒**（`MaxTotalDuration`），单步 **120 秒**（`MaxStepDuration`），宽限期 **5 秒**（`KillGrace`）。总预算必须大于各步之和：`install.*` 是两步（`apt-get update` + `apt-get install`），两步各 120 秒最坏 240 秒。反过来的配比（总 120 秒、单步 90 秒）会让慢镜像下第二步必然被总时长掐断。
- **超时杀整个进程组**：`Setpgid` 后 `kill(-pgid, SIGTERM)`，宽限期后 `kill(-pgid, SIGKILL)`。只杀父进程会留下持有 `/var/lib/dpkg/lock-frontend` 的孤儿 `dpkg`，之后每次装包都失败在「Could not get lock」。
- **动作不绑在请求的 ctx 上**：`context.WithoutCancel(r.Context())` + 自己的预算。客户端断开（刷新、关标签）不会中断正在跑的 `apt-get`——装到一半被杀比慢更危险。
- **每步输出只保留尾部 8 KiB**（`MaxOutputBytes`）。
- **daemon 从不自己提权**：需要 root 的动作在非 root 进程里只走 `sudo -n -- <固定 argv>`（前缀编译期常量，`-n` 表示绝不交互）。能不能走取决于用户是否装了一次性授权的那份 sudoers 片段（见下面「提权通道」）；没装就 `available:false` + 一条可复制的手工命令，绝不偷偷换别的提权手段（没有 setuid、没有 setgid、没有任何「写 sudoers」的代码路径）。
- **每个动作都必须有一条 `verifyCheckId`，且该 id 必须存在于 §10 的 15 条检查里**；daemon 启动时断言，对不上直接起不来（`log.Fatalf`）。**这是有意的取舍**：一项纯代码一致性错误（例如有人把 doctor 的 `node` 改名）会让 daemon 在启动时崩（crash-loop），而不是带着一条没有依据的「能改系统」的动作继续跑；自己的 bug 要早暴露。`main_test.go` 里的装配测试用真实 doctor 检查集跑这条断言，所以 CI 会先红。
- **零第三方依赖**：只用标准库。

### 跨站防护
这个端点同样走 §12 的跨站守卫中间件（**不是**它专有的）：带 body 的请求必须是 `application/json`（否则 `415`）、`Sec-Fetch-Site` 只能是 `same-origin` / `none`、`Origin` 只能是同源或 `allowedOrigins` 里的值（`null` 一律拒绝）。此外它还有两道自己的门：`{"confirm": true}`（400）与「需要 root 的动作只接受本机来源」（403）。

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
- `running` 非 `null` 时是 `{ "id": "install.node", "startedAt": "…" }`，前端据此禁用所有按钮。
- `group` ∈ `deps` | `config`；`dependsOn` 在 v1 恒为 `[]`（字段保留给后续版本，前端不要依赖它非空）。
- **这个接口不产生子进程**：`available` 的推导只读 `PATH`、`config.json`、`/etc/os-release`、`/run/systemd/system`（以及目标 systemd 单元文件）与最近一次体检的缓存。

### 可用性推导（`available` / `blockedReason`）
判定顺序固定，第一个命中的就是 `blockedReason`：

| # | 条件 | `available` | `blockedReason`（人话） |
| --- | --- | --- | --- |
| 1 | 计划判定「本机不该跑」 | `false` | 认不出发行版 → `不认识的发行版，请手动安装`；进程不是 root → 说明这是刻意降级并给出可手工执行的命令；没有 systemd → 说明缺前提；既有 systemd 单元内容不同 → 说明没有覆盖并给出差异摘要 |
| 2 | 计划判定「已经做好了」 | `false` | 已装好 / 已有 token / 已是回环地址 / 单元已注册 |
| 3 | 体检结论 | 见下 | 已经是 ok、体检里这项不适用… |
| 4 | 其余 | `true` | `""` |

体检那一层按动作性质分两种（`availableWhen`）：

- `check-missing`（`install.*` / `set.*`）：**该检查是 `warn` 或 `fail` 才 `true`**——已经 `ok` 的动作不必再跑；检查是 `skip` 则此路不通。
- `check-present`（`enable.autostart`）：**该检查是 `ok` 才 `true`**——它消费的是「有没有 systemd」这个前提，而不是「已经注册好了」。是否已经 enabled/active 在 `POST` 时判定（见「幂等」）。

**非 root 部署是刻意降级，不是 bug**：`packaging/ai-stationd.service` 推荐的部署是工作站用户身份，需要 root 的动作那时只有两条路：

1. **装一次提权规则**（`enable.privileged` → 复制 `installCommand` 执行一次）→ 三个 `install.*` 真的能一键；`enable.autostart` 还要求单元文件已经按 `packaging/ai-stationd.service` 装好（写 `/etc/systemd/system` 不在规则授权里，daemon 也不会用 `tee`/`install` 这类写文件命令去绕）。规则只授权那几条固定命令（Debian 六条、Arch/Fedora 五条），删文件即收回。
2. **不装**（或用完就删）→ 它们恒为 `available:false`，`blockedReason` 给出「以 root 启动 daemon，或手工执行 `<命令>`」。

daemon **从不自己提权**（不做 `sudo` 提权之外的任何手段、不做 setuid、不写 sudoers）：一个能自己提权的守护进程等于把「执行面收成有限集合」作废。想彻底不用规则，就用 root 起 daemon（代价：自检里依赖用户会话的项会失败）。

### `POST /api/actions/{id}/run`
请求体只有 `{"confirm": true}`：没有 `confirm: true` → `400`（原样只认这一个字段，其它字段一律忽略）。请求还必须满足上面「跨站防护」的三条。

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
- 成功后**自动重跑对应体检并回填 `verify`**，用户不用再点一次体检。`verify.status` 取值同 §10，`detail` 是那条检查的解释；改了配置的动作会追加「配置文件已写盘，daemon 重启后生效」。
- **`prepared`（只在 `enable.privileged` 成功时出现）**：`{path, mode, content, sha256, installCommand, revertCommand, omitted}`，内容与口径见下面「提权通道」。它**不会被自动安装，也不会被写盘**。
- **`secret`（只在 `set.token` 成功时出现一次）**：明文 token 放在响应顶层的 `secret` 字段，界面应一次性展示 + 提供复制，并明写「只显示这一次」。`steps[].output`、`verify`、审计日志、`GET /api/actions` 与任何后续接口都**不会**再出现它。

状态码（判定顺序就是这个顺序：**`415` → `403`（跨站守卫，在中间件里先跑，见 §12；`415` 只对带 body 的请求生效）** → `404`（查不到）→ `400`（缺 confirm）→ `403`（来源不是本机）→ `409` → `200`）：

| 码 | 含义 | 说明 |
| --- | --- | --- |
| `404` | 没有这个 id | 枚举查表；`../../etc/passwd`、`install.node;rm -rf /`、`$(whoami)` 等一律到此为止，不产生任何执行。空串与含 `/` 的串由 mux 的路径清洗先处理（`3xx` 或路由不匹配），响应体不是本节的 `{error,detail}` 形状 |
| `415` | **带 body** 但 `Content-Type` 不是 `application/json` | 跨站页面的简单请求在这里被挡住（见 §12 第 1 关）；无 body 的请求不受此限 |
| `403` | `Origin` / `Sec-Fetch-Site` 不合法，或远程触发 `needsRoot` / `localOnly` 动作 | 带代理头也算远程；`detail` 说明来源与原因 |
| `400` | 缺 `confirm: true` | 请求体不合法 |
| `409` | 已有动作在跑 / 动作现在不能执行 | 并发只允许一个；发行版不认识、进程不是 root、缺前提、既有单元内容冲突也归到这里，`detail` 给人话 |
| `200` | 执行过（含 `ok: false`） | 执行过的事实要如实返回 |

错误体统一是 `{"error": "一句话", "detail": "为什么，怎么办"}`。

### 七个动作（v1 就这七个，id 固定）

| id | 干什么 | `needsRoot` | 只允许本机 | 幂等判定（已做好就不执行） | `verifyCheckId` | `requiresRestart` |
|---|---|---|---|---|---|---|
| `install.curl` | 装 curl | 是 | 是 | `LookPath("curl")` 已有 → 跳过 | `curl` | 否 |
| `install.node` | 装 Node.js + npm | 是 | 是 | `LookPath("node")` 已有 → 跳过 | `node` | 否 |
| `install.git` | 装 git | 是 | 是 | `LookPath("git")` 已有 → 跳过 | `git` | 否 |
| `set.token` | 生成 32 字节随机 token 写进 `config.json` | 否 | 否* | 已有非空 token → 跳过 | `token` | **是** |
| `set.listen-loopback` | 把 `addr` 改回 `127.0.0.1:<原端口>` | 否 | 是 | 已是回环 → 跳过 | `listen-addr` | **是** |
| `enable.autostart` | 注册 systemd 单元并 `enable --now` | 是 | 是 | 已 enabled 且 active → 跳过 | `systemd` | 否 |
| `enable.privileged` | **生成**提权用的 sudoers 片段（不写盘、不安装） | 否 | 是 | 体检 `sudo-rule` 是 `ok` 且与当前生成一致 → 跳过 | `sudo-rule` | 否 |

\* `set.token` 没有单独的来源门：没有 token 时鉴权中间件本来就只允许回环（见文首鉴权说明），有 token 时它又会被幂等判定跳过。

- 幂等命中时返回 `200` + `ok: true` + `"skipped": true` + `skipReason`，`steps` 为空数组：**跳过就是跳过，不假装执行过**，也不写审计日志。`enable.privileged` 在 `privilege.mode` 是 `installed`（已装且一致）或 `wider`（本机已有整机免密，规则没价值）时都判为跳过，`skipReason` 分别说明原因。
- `install.*` 的判定顺序是「已装好 → 认得出发行版 → 有权限」，所以真机上已经装好的依赖会显示「已是 ok，不用再跑」，而不是「进程没有权限」。
- **`set.token`**：读现有 `config.json` 的全部字段 → 只改 `token` → 原子写（同目录临时文件 → `fsync` → `rename`）→ **权限强制 `0600`**（不沿用旧权限位：旧文件是 0644 时新 token 会被同机其它用户读到）。token 是 32 字节随机数的十六进制（64 位），**明文只在那一次响应的 `secret` 字段里出现**，步骤输出只说路径与长度。`AI_STATION_TOKEN` 环境变量存在时该动作 `available: false`（改文件不会生效）。
- **`set.listen-loopback`**：保留原端口（解析不出或越界时用 `7777`），只把主机部分换成 `127.0.0.1`。它**只接受本机来源**：远程触发等于把远程客户端自己锁在门外。`AI_STATION_ADDR` 环境变量存在时同理不可用。
- **`enable.autostart`**：单元内容来自 `packaging/ai-stationd.service`（`daemon/internal/actions/assets/` 里是同一内容的副本，`go test` 会比对两边），按**运行 daemon 的那个用户**填好 `User`（用户名）、`Group`（**主组名**，不是用户名）、`UID`、`HOME`、`PATH`，`ExecStart` 用 `os.Executable()` 解析出的**真实路径**（不硬编码 `/usr/local/bin/ai-stationd`），再 `systemctl daemon-reload`、`systemctl enable --now ai-stationd.service`。
  - **绝不静默覆盖**：目标单元已存在且内容与本次生成的不同 → 不写、不覆盖，`available:false` + `blockedReason` 给出「已存在 …，内容与本次模板不同，没有覆盖」与**差异摘要**；`POST` 返回 `409`，`detail` 同样是这段文字。已有的 `User=` / `ExecStart=` 一行都不会被动。
  - 内容一致时只补齐 enable（保留既有权限位）。
  - 没有 systemd（`/run/systemd/system` 不存在或没有 `systemctl`）时 `available: false`，不猜。
  - 填充前校验每个字段只含 `[A-Za-z0-9._@/-]`：被手改过的 `/etc/passwd` 不能往 root 拥有的单元里塞换行与额外指令。

### 提权通道（`enable.privileged` + `sudo -n`）
**这条规则是用户对系统的一次性授权**：daemon 只生成内容，安装那一下必须由用户以 root 自己做。

`enable.privileged` 只做一件事——把「这台机器上、按当前发行版与真实二进制路径该长什么样」的 sudoers 片段渲染出来：

```json
{
  "id": "enable.privileged",
  "ok": true,
  "prepared": {
    "path": "/etc/sudoers.d/ai-stationd",
    "mode": "0440",
    "content": "# 由 ai-stationd 生成：这是用户对系统的一次性授权。\n…\nCmnd_Alias AI_STATION_OPS = /usr/bin/apt-get update, /usr/bin/apt-get install -y curl, /usr/bin/apt-get install -y nodejs npm, /usr/bin/apt-get install -y git, /usr/bin/systemctl daemon-reload, /usr/bin/systemctl enable --now ai-stationd.service\nbuilder workstation = (root) NOPASSWD: AI_STATION_OPS\n",
    "sha256": "…",
    "installCommand": "printf '%s\\n' '# 由 ai-stationd 生成…' '…' 'builder workstation = (root) NOPASSWD: AI_STATION_OPS' | sudo tee /etc/sudoers.d/ai-stationd >/dev/null && sudo chmod 0440 /etc/sudoers.d/ai-stationd",
    "revertCommand": "sudo rm -f /etc/sudoers.d/ai-stationd",
    "omitted": []
  }
}
```

生成口径（逐条都是硬约束）：

- **不出现 `ALL`、不出现通配 `*`**：连主机字段都写本机主机名（`ID=…` 与 `hostname` 一致）而不是 `ALL`；主机名或用户名改过，规则会失配——那时 `sudo -n` 失败、体检给 `warn(stale)`，重新生成即可。
- **每条命令都是绝对路径**：用 `exec.LookPath` 解析（`apt-get` / `pacman` / `dnf` / `systemctl`）后写进规则；**解析不到的动作就不进规则**，并在 `prepared.omitted` 与步骤输出里说明原因（认不出发行版、找不到包管理器…）。一条都解析不到时直接报错，不生成空规则。
- 装包命令按发行版族给（Debian：`apt-get update` + 三条 `apt-get install -y <pkg…>`；Arch：`pacman -S --noconfirm <pkg…>`；Fedora：`dnf install -y <pkg…>`）；开机自启给 `systemctl daemon-reload` 与 `systemctl enable --now ai-stationd.service`。
- 内容在返回前做**语法自证**（不需要 `visudo`）：不含 `ALL` / `*`、每条命令以 `/` 开头、每段 token 只含 `[A-Za-z0-9._@/:=+-]`、以换行结尾。
- **绝不写 `/etc/sudoers.d`**：本进程没有任何向这个路径写文件的代码路径（`go test` 有源码扫描用例守这条），响应里的 `installCommand` 只是给用户复制的文本。
- **进规则的路径必须可信**：每条 `LookPath` 结果在进规则前要过所有权校验——路径字符集安全（无空格/引号/换行/控制字符/通配）、解析符号链接后的真实路径与它每一级父目录都是 **root 所有且组/其他不可写**、文件本身有可执行位且 `mode & 022 == 0`。任何一条不满足就**不进规则**，原因写进 `prepared.omitted`。（否则 `PATH` 里一个用户可写的 `pacman` 就会把 root 交出去。）
- **`installCommand` 是单行 `printf | sudo tee`，不用 heredoc**：内容每一行都是单引号参数（内部 `'` 用 `'\''` 转义），粘贴时内容里的换行不会变成终端里的新命令。旧做法（`<<'EOF'`）一旦路径里混进 `\nEOF\n` 就会被打断成「注入行 + 用户真的执行了它」。

装好之后，需要 root 的动作在非 root 进程里执行 `sudo -n -- <固定 argv>`。**规则没装/不匹配时**：`sudo` 立刻失败（`-n` 不交互），动作返回 `200` + `ok:false`，`steps[].output` 里保留**原始 stderr**（例如 `sudo: a password is required`），`error` 指向 `enable.privileged`。`GET /api/actions` 里每个需要 root 的动作都带 `privilege` 字段，把三种状态分开：

| `privilege.mode` | 含义 | 行为 |
| --- | --- | --- |
| `root` | daemon 本身以 root 运行 | 直接执行，不需要规则 |
| `installed` | 装了提权规则，且与当前生成一致 | 走 `sudo -n --` |
| `wider` | **这台机器的用户本来就能免密执行更多东西**（`sudo -n -l` 里有 `NOPASSWD: ALL` 或更宽条目） | 通道可用（`sudo -n` 本来就能跑），但 `privilege.detail` 明说「本功能的最小规则不会增加任何限制」；`enable.privileged` 直接 `available:false`，不再诱导重复安装 |
| `missing` | 没有可用的规则（未装 / 内容过期 / 读不到） | `available:false`，`blockedReason` 指向 `enable.privileged` |

需要 root 的动作**不可用**时，`blockedReason` 末尾还会带一句「提权状态：进程本身是 root / 已装提权规则（sudo -n）/ 未装提权规则（见动作 enable.privileged）」，三种状态在文本里也能一眼分辨。

**收回授权**就是删掉那个文件：`sudo rm -f /etc/sudoers.d/ai-stationd`（`prepared.revertCommand`）。删掉之后四个需要 root 的动作立刻回到 `available:false` + 「手工执行」的降级行为。

**威胁模型（写清楚，别让这条通道看起来比它实际更强）**：

- **能写 `/etc/sudoers.d/` 的人本来就有 root**（那是 root:root 的目录，写它需要 root 或等价权限）。所以这份片段不是「给用户开了新口子」，而是把「用户本来就能用 root 做的事」收窄成几条固定命令：Debian 系是 `apt-get update` + 三条 `apt-get install -y …`，Arch/Fedora 是三条对应包管理器的装包命令，再加 `systemctl daemon-reload` 与 `systemctl enable --now ai-stationd.service`。
- 规则生效期间，daemon 这个进程（以及能调用它的人）可以**免密**执行上面这六条。所以：daemon 的 token 与来源门仍然是必要的（§11 前文与 §10 的 `token` 检查），否则「能点按钮的人」= 「能免密跑这六条命令的人」。
- `apt-get install -y` 本身能从仓库装包，这已经是相当宽的权限（安装一个恶意包等于任意代码执行）。这是「真一键」的代价，所以默认**不安装**、由用户自己决定；不想承担就把文件删掉，回到「给你命令」。
- daemon 侧仍是固定 `argv` + 固定前缀：没有任何「把用户输入拼进命令」的路径，规则内容也不接受任何调用方输入。
- 规则文件与 `sudo -n -l` 的核对结果会进体检（第 15 条）；daemon 启动日志会打**期望的 sha256**（能读到文件时同时打实际值），事后 `sha256sum /etc/sudoers.d/ai-stationd` 一比就知道有没有被改过。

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
- 幂等跳过、`404/400/403/415/409` 都不写审计（没有执行）。
- 动作目录与进度是内存状态：daemon 重启后 `running` 回到 `null`，不做持久化。

### 与 §10 的分工
- `/api/doctor` 回答「这台机器**现在**什么状态」，配置项由 daemon 启动时读一次，改配置要重启；
- 动作的 `verify` 回答「我**刚才那一下**改对了吗」，改了配置的动作按**磁盘上的新配置**跑一遍体检（用一次性 checker），所以 `verify.status` 可能比同时刻的 `/api/doctor` 更「绿」——这是有意的，两边各自的语义都写在这里。

### 部署前提与残余风险
- **反代必须转发代理头**。整道「只允许本机」的门只有一条判据：有没有代理头。如果 Caddy/nginx 被显式配成不转发 `X-Forwarded-For`（`proxy_set_header X-Forwarded-For "";`、关掉 `proxy_pass_request_headers`，或用了不写这些头的隧道/端口映射），远程请求的 `RemoteAddr` 就是 `127.0.0.1`、代理头一个都没有 → 这道门**失效**，此时**只有 token 是防线**（无 token 时等于对外裸奔）。`doctor` 的 `token` 检查会提示这一点。
- **反代 / web 预览必须配置 `allowedOrigins`**，否则跨站防护第 2 层会把浏览器发来的动作请求全部 `403`（curl 与桌面端原生请求不带 `Origin`，不受影响）。
- **`http.Server.WriteTimeout` 是 320 秒** = 300 秒动作预算 + 20 秒余量。改预算时这个数要跟着改，否则长动作会被提前掐断。
- 结构性加固（给「能改系统」的动作单开一个只监听 `127.0.0.1` 的端口或 Unix socket，让反代结构上到不了）留到下一个里程碑：那时这整道来源门可以从「猜头」退化成「端口即策略」。

## 12. 跨站守卫（所有非 GET/HEAD 请求）
**任意网页都不能让这台机器改状态，但正常客户端也不能被误伤。** 这条不是某一个端点的事，是**一个中间件**：

```
请求 → CORS（处理预检，只为白名单 Origin 回 ACAO） → 跨站守卫 → 鉴权（Bearer / 回环） → 路由
```

对 **除 `GET` / `HEAD` 之外的所有请求**（`POST` / `PUT` / `PATCH` / `DELETE`）按顺序检查：

| # | 条件 | 结果 |
| --- | --- | --- |
| 1 | **请求带 body**（`Content-Length > 0`，或长度未知的 chunked）且 `Content-Type` 不是 `application/json` | `415` |
| 2 | **请求不带 body** | 不检查 `Content-Type`（桌面端的 `runSelftest` / `restartService` 就是无 body 的 POST） |
| 3 | `Sec-Fetch-Site` 存在且是 `cross-site` / `same-site` | `403` |
| 4 | `Sec-Fetch-Site` 是 `same-origin` / `none`，或不存在 | 继续看 `Origin` |
| 5 | `Origin` 是 `null`（沙箱 iframe） | `403` |
| 6 | `Origin` 与请求自身的 `scheme://host[:port]` 相同（`Host` 头 + 直连看 TLS / 反代看 `X-Forwarded-Proto`） | **放行**（同源页面不需要配置白名单） |
| 7 | `Origin` 在 `allowedOrigins` 里 | 放行 |
| 8 | 其余 `Origin` | `403` |
| 9 | `Origin` 缺失（curl / 桌面端原生请求） | 放行，由 Bearer 鉴权与来源门负责 |

覆盖的端点（当前全部改状态的接口）：

| 端点 | 有无 body | 说明 |
| --- | --- | --- |
| `POST /api/selftest/run` | 无 | 触发一次自检（会执行外部命令） |
| `POST /api/services/{id}/restart` | 无 | 重启清单内服务 |
| `PUT /api/manifest` | 有 | 重写 `services.json`（必须 JSON） |
| `PUT /api/links` | 有 | 重写 `links.json`（必须 JSON） |
| `POST /api/actions/{id}/run` | 有 | 受控执行面（§11），额外还有 `confirm:true` 与来源门 |

要点与理由：

- **「有 body 才要求 JSON」是主防线**：跨站页面的「简单请求」（`text/plain` / 表单）**一定带 body**、类型不是 JSON，因此在第 1 关被 `415` 挡住——而它想触发改状态，必须带 body。第 3、5 关覆盖「预检被绕过」「浏览器不发预检」的残余情况；第 6 关是「同源页面别被误伤」。
- **同源判断**：`Origin` 的 `host[:port]` 与请求 `Host` 相同，且（能判断 scheme 时）scheme 也相同——直连看 `r.TLS`，反代看 `X-Forwarded-Proto`（nginx 默认会转发）。判断不了 scheme（普通 HTTP 直连又没转发头）时只比 host。
- **`Origin` 缺失才放行**：curl、桌面端原生请求没有浏览器上下文，不带 `Origin` / `Sec-Fetch-Site`。
- **守卫在鉴权之前**：跨站请求无论带不带 token 都被拒，响应也不会泄露「token 对不对」。`GET` / `HEAD` 不经过守卫（读接口没有副作用，预检与探活也依赖它们），鉴权仍照旧生效。
- **反代 / web 预览部署**：同源页面走第 6 关，不需要把域名抄进 `allowedOrigins`；只有「前端与 daemon 不同源」（跨域直连）才需要配置白名单（`docs/CONFIG.md`）。
- 端点自己的业务错误（例如「该服务被禁止从界面重启」的 `403`）与守卫的 `403` 是两回事：守卫的错误体固定是 `{"error": "Origin 不被允许…" / "Sec-Fetch-Site 是 …" / "Content-Type 必须是 …"}`。

## 13. 装配（stack）：`GET /api/stack` & `GET /api/stack/status`
**把 M5 的只读计划与现状从 CLI 挪到 HTTP 面**，桌面端「装配」页（M7）才能渲染。装配的语义、配方格式与安全边界一律以 `docs/STACK-CONTRACT.md` 为准，本节只定 HTTP 形状。

**硬边界：只读。** 这两个端点**不执行 install / uninstall**，也没有 `apply`（应用内装配属于 M8，见 `docs/ARCHITECTURE.md` 的 M7/M8）；除了 `status` 会跑 `verify.kind=command` 的固定 argv，daemon 不产生任何其它子进程。将来加写操作必须走 §12 的同一套中间件（跨站守卫 + 鉴权 + JSON 请求体），不许在这两个 GET 之外另开一条口子。

**`command` 判据的 argv 只来自配方文件，调用方无法传命令**：`?recipes=` 只能指定「去哪读配方」，不能塞命令进来；而且**只有内置配方**（随二进制分发，等价于代码）允许 `verify.kind=command`——用户目录里的配方带 command 一律在加载阶段被拒（`400`，见状态码表），`docs/STACK-CONTRACT.md` §4.1 是这条的权威表述。

| 端点 | 用途 | 探测 | 缓存 |
| --- | --- | --- | --- |
| `GET /api/stack` | 出装配计划：有序步骤、安装方式、体积、端口、权限、运行方式（`service`）、验收判据、agent 配置（`agents`） | 否（纯数据计算） | 不缓存 |
| `GET /api/stack/status` | 报现状：每个组件在不在位、验收判据过没过 | 是（PATH / systemctl / docker / 回环端口 / 一次 http 或命令判据） | **10 秒**（与 §10 体检同为探测类） |

### 查询参数（两个端点共用）

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `stack` | 否 | 档位 id，默认 `orca`（`docs/STACK-CONTRACT.md` §1）。不认识的 id → `404`，响应体列出可用档位。 |
| `recipes` | 否 | 追加一个配方目录，**可重复**（`?recipes=/a&recipes=/b`）；同 `id` 覆盖内置，`<dir>/stacks/*.json` 追加档位。目录不存在或不是目录 → `400`。环境变量 `AI_STATION_RECIPES` 也会追加，与 CLI 完全同一套（否则同一个 daemon 的 CLI 与界面会读到两份不同的配方集）。 |
| `agents` | 否 | 追加一个 agent 配置目录，**可重复**；同 `id` 视为重复 → `400`。环境变量 `AI_STATION_AGENTS` 也会追加，与 CLI `stack plan --agents` 同一套。 |

### `GET /api/stack`

```json
{
  "generator": { "name": "ai-stationd", "version": "0.6.4", "schemaVersion": 1 },
  "availableStacks": [
    { "id": "minimal", "title": "先把控制面跑通", "desc": "只装守护进程，其余靠自动发现……", "isDefault": false },
    { "id": "orca", "title": "以 Orca 为工作台（默认档：三件）", "desc": "常开 Linux 上只跑三件：Orca 工作台 + magpie 模型网关 + 一个 markdown 知识库目录……", "isDefault": true }
  ],
  "stack": {
    "id": "orca",
    "title": "以 Orca 为工作台（默认档：三件）",
    "desc": "常开 Linux 上只跑三件：……",
    "components": [
      { "id": "orca", "title": "Orca 工作台（host）", "role": "required" },
      { "id": "magpie", "title": "模型网关（magpie）", "role": "required" },
      { "id": "kb", "title": "markdown 知识库（默认，零服务）", "role": "required" }
    ]
  },
  "steps": [
    {
      "order": 1,
      "componentId": "orca",
      "title": "Orca 工作台（host）",
      "role": "required",
      "kind": "user",
      "installer": "release 二进制 stablyai/orca ← orca-server-linux-{arch}.tar.gz",
      "dependsOn": [],
      "ports": [6768],
      "sizeMB": 178,
      "requiresRoot": false,
      "service": {
        "manager": "systemd-user",
        "unit": "orca-serve.service",
        "exec": "~/.local/bin/orca-ide",
        "args": ["serve", "--bind", "0.0.0.0", "--pairing-address", "@LAN_ADDRESS@", "--port", "6768"],
        "envKeys": ["PATH"],
        "enable": true
      },
      "verify": ["tcp 127.0.0.1:6768 可连", "命令 orca-ide --version 退出码 0"],
      "notes": "……"
    },
    {
      "order": 3,
      "componentId": "kb",
      "title": "markdown 知识库（默认，零服务）",
      "role": "required",
      "kind": "paths",
      "installer": "建目录 ~/ai-workstation/kb",
      "dependsOn": [],
      "ports": [],
      "sizeMB": 0,
      "requiresRoot": false,
      "verify": ["目录 ~/ai-workstation/kb 存在且可读"],
      "notes": "……"
    }
  ],
  "agents": [
    {
      "order": 2,
      "id": "claude",
      "title": "Claude Code",
      "path": "~/.claude/settings.json",
      "format": "json-merge",
      "keys": [
        { "key": "env.ANTHROPIC_AUTH_TOKEN", "value": "***" },
        { "key": "env.ANTHROPIC_BASE_URL", "value": "{{gateway.baseUrl}}" }
      ]
    }
  ]
}
```

字段口径：

- `generator`：`name` 固定 `ai-stationd`；`version` 是 daemon 版本（未注入时 `dev`，不谎报）；`schemaVersion` 是配方契约版本（当前 `1`）。**前端不认这个版本就别渲染**，与配方文件的 `schemaVersion` 同一条规矩：不猜、不降级。
- `availableStacks[]`：**有哪些档位可选**（装配页的档位选择器就吃这一段，不再有独立的 list 端点）。四项：
  - `id` / `title` / `desc`：档位文件的同名字段；`desc` 模板直出，不截断（前端按需省略）。
  - `isDefault`：恰有一个 `true`，就是 `docs/STACK-CONTRACT.md` §1 的默认档（当前 `orca`）；与 CLI 输出里那个 `*` 同源（同一个 `DefaultStackID`）。
  - **按 `id` 排序**（与 CLI `stack list` 的列举顺序一致），空集合是 `[]` 不给 `null`；`recipes` 追加进来的档位也在这里出现（否则前端选不到它）。
  - 数据来自 `internal/stack` 的同一份列举实现（`Set.StackList`），CLI `stack list --json` 与本字段是同一份字段名，**不各算一遍**。
  - 它回答「有哪些档位、哪个是默认」；**组件数**看 `steps`（`stack.components` 只含档位写明的组件，`steps` 含依赖闭包）。
- **一个档位都没有**（`recipes` 目录合法但没有 `stacks/` 内容，也没有内置档位）：**不是错误**，仍是 `200`——`availableStacks` 为 `[]`、`stack` 是空壳（`id` / `title` / `desc` 都是空串、`components` 为 `[]`）、`steps` 为 `[]`，`stack` 参数这时无意义（不报 `404`）。界面据此显示「没有找到任何档位」，而不是一个 400。
- `stack`：本次请求**实际生效**的档位（`stack` 参数缺省时就是默认档）。`stack.components`：档位文件里**写明**的组件（顺序即人的意图），带 `title` 与 `role`（`required` / `recommended` / `optional`）。只被 `dependsOn` 拉进来的组件**不在这里**，只在 `steps` 里出现。
- `steps`：**拓扑序**（依赖必在依赖者之前；同层按档位书写顺序），`order` 从 1 连续。`componentId` 就是配方 `id`（此处改名是为了不和「步骤序号」混淆，是本节唯一的字段改名）。
  - `role`：`required` / `recommended` / `optional`，或 `dependency`——后者表示「档位没写、但被依赖闭包补进来」的组件。
  - `installer`：压成一行的安装说明（与 CLI `stack plan` 同一份 `DescribeInstall` 输出），**不是**可执行字符串。
  - `verify`：压成一行的验收判据说明（`DescribeVerify`），与 CLI 同一份文本；结构化结论在 `/api/stack/status` 的 `verify[]` 里。
  - 空集合一律 `[]`，不给 `null`（`dependsOn` / `ports` / `verify` / `agents`）。
  - `service`：**可选字段**，只有配方里写了 service 块才出现（当前 orca / magpie 一定出现）。
    `unit` 已规范化成带 `.service` 的名字；`envKeys` **只有键名**——`env` 的值一律不出现在
    HTTP 响应里（真机上 magpie 的 unit 带 `MAGPIE_WEB_KEY`），执行时才用真值。
    `enable: false` 表示「写 unit 但不 enable、不启动」，语义见 `docs/STACK-CONTRACT.md` §2.1.1。
  - `args` 里的 `@LAN_ADDRESS@` 是占位符：M6 装配时换成本机局域网地址（取不到时用 `127.0.0.1`）。
- `agents`：「把本机已装的 agent 接到网关」的**配置区块**，与 `steps` 并列、**不是安装步**。
  每一项是一次「合并写配置」：`path` + `format`（`json-merge` / `toml-merge` / `yaml-merge` / `env-append`）
  + `keys[]`。`keys[].value` 已打码：含 `{{gateway.key}}` 的显示 `***`，地址类占位符原样保留
  （用户要知道自己被接到哪）。数据来自 `agents/` 配方与 CLI `stack plan` 同一份 `PlanSteps`，不另算一遍。
- 计划是**纯计算结果**：生成它不碰系统、不产生子进程，所以不缓存，也不受 §12 跨站守卫影响。

### `GET /api/stack/status`

```json
{
  "generator": { "name": "ai-stationd", "version": "0.6.4", "schemaVersion": 1 },
  "stack": { "id": "orca", "title": "以 Orca 为工作台（默认档）" },
  "components": [
    {
      "id": "ai-stationd",
      "title": "本控制面（ai-stationd）",
      "role": "required",
      "kind": "system",
      "present": true,
      "version": "0.6.4",
      "evidence": ["二进制 /usr/local/bin/ai-stationd", "unit ai-stationd.service active", "端口 127.0.0.1:7777 有应答"],
      "verify": [
        { "kind": "tcp", "ok": true, "detail": "tcp 127.0.0.1:7777 可连" },
        { "kind": "http", "ok": true, "detail": "GET http://127.0.0.1:7777/api/health 返回 200，响应体含「\"ok\":true」" }
      ]
    }
  ],
  "summary": { "present": 1, "missing": 6, "requiredMissing": 1 }
}
```

字段口径：

- `components[]`：与 `steps` 同序、同组件集（同一份 `BuildPlan` 展开），`kind` 来自配方，`role` 语义同上一节。
- `present`：**只认「装过」的证据**（二进制在 PATH / unit `active` / 容器 `running`），与 CLI `stack status` 的 `installed` 同一判定；端口有应答只作 `evidence`，不单独判在位（可能是别的进程）。
- `evidence`：如实写的证据列表，包括否定证据（「二进制 x 不在 PATH」「unit x 未注册」）与跳过说明（本机没有 systemd / docker 时说「跳过」，不当成「未安装」）。
- `components[].version`：探不到版本时**整个字段省略**（`omitempty`），不写空串；界面按可选字段处理。
- `verify[]`：**验收判据的实际结论**，`ok` 与 `present` 分开——在位不等于验收过（契约 §2.4：命令返回 0 不算完成，验收过了才算）。
  - `kind` ∈ `tcp` | `http` | `command`；
  - `detail` 必须说明差在哪（连不上 / 状态码不对 / 响应体没有关键片段 / 退出码不是期望值 / 命令跑不起来）；判据没法判（探针不可用）时也写「跳过：……」，不伪装成「没通过」。
  - `command` 判据跑的是**配方里写死的 argv**，`exec.CommandContext(argv...)`，没有 `sh -c`、没有拼接、没有调用方能影响的输入；这是本端点唯一会跑子进程的地方。
- `summary`：`present` + `missing` = 组件总数；`requiredMissing` 只数 `role=required` 的缺失项——**它就是 CLI `stack status` 退出码 1 的判据**，HTTP 面不另立一套：`requiredMissing > 0` 即「这个档位还不能用」。
- 缓存 **10 秒**（与 §10 体检同档），缓存键 = `stack` + `recipes` 目录列表：换档位或换配方目录是不同键，不会读到别人的结论；缓存期内连续请求**不再探测**。`generator.version` 等元信息随每次响应给出，不受缓存影响。

### 状态码

| 情况 | 状态码 | 响应体要点 |
| --- | --- | --- |
| 正常 | `200` | 见上 |
| `recipes` 目录不存在 / 不是目录 | `400` | `error`：「配方目录不可用：<dir>」；`detail` 说明必须是已存在的目录 |
| 配方内容不合规（JSON 错、installer 非法、依赖成环、组件不存在……） | `400` | `error`：第一条不合规的位置（`file: field msg`），`file` / `field` 单列字段，`detail`：整份请求被拒，不跳过、不降级 |
| `schemaVersion` 不认（配方文件里不是 `1`） | `400` | `field: "schemaVersion"`，`detail`：不认识的 schemaVersion，只认 1，不猜、不降级解析 |
| **用户配方**带 `verify.kind=command`（`?recipes=` / `AI_STATION_RECIPES` 里的配方） | `400` | `field: "verify[N].kind"`，`file` 是该配方文件；`error` 含「用户配方不允许 command 判据」；整份请求被拒，不静默跳过 |
| 一个档位都没有 | `200` | `availableStacks: []`、`stack` 空壳、`steps: []`、`agents: []`（见上，**不是** 400/404），`/status` 同理回空 `components` 与零计数 |
| `agents` 目录不可用 / agent 配置不合规（含用户配方带 `command` 判据） | `400` | 整份拒绝并给出 `file` / `field`，不跳过、不降级 |
| 未知 `stack` | `404` | `error`：「没有这个档位：<id>」；`detail` 列出可用档位 |
| 没带 / 带错 Bearer Token | `401` | 与其它端点同一中间件、同一套文案（见文首） |
| 非 `GET` | `405` | 由路由拒绝：这两个端点没有写方法 |

### 与其它契约的关系

- 数据来源是 `internal/stack`（`BuildPlan` / `recipeStatus` / `Verify`）的**同一份结果**，CLI 与 HTTP 不各算一遍；本节只做形状转换（`id` → `componentId`）。
- 装配完成后把组件写进服务清单（§9）属于 M6 的事；**HTTP 面不写任何文件**。
- `status` 的 `verify[]` 与 §10 体检的分工：体检回答「这台机器还差什么」（工作站层面），`status` 回答「这个档位的组件装没装、验收过没过」（装配层面），两者不合并。
