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
