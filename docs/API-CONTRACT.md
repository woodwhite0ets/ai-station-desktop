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
读取配置项 `servicesPath`（或环境变量 `SERVICES_JSON_PATH`）指向的清单并探测实时状态。

- 未配置清单或文件读不到时，自动发现本机 `systemd`（user / system）与 `docker ps` 服务兜底（`source: "discovered"`）。
- 每项带 `source` 字段：`inventory`（用户清单）/ `discovered`（自动发现）。
- 探活能力缺失（例如没有 `systemctl`）时仍然 `200`，用 `available: false` + `reason` 说明。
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
      "desc": "Orca headless runtime"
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
