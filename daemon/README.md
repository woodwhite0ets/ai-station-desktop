# ai-stationd — Linux 守护进程（M1）

单二进制、纯标准库、只读采集。接口契约见 [`../docs/API-CONTRACT.md`](../docs/API-CONTRACT.md)。

```bash
cd daemon
go build -o ai-stationd .          # 需要 Go 1.22+（仓库根 .mise.toml 已 pin）
AI_STATION_TOKEN=xxx ./ai-stationd --addr 127.0.0.1:7777
curl -s localhost:7777/api/health
```

## 配置（全部来自环境变量，源码不含任何地址与凭据）

| 变量 | 默认值 | 说明 |
|---|---|---|
| `AI_STATION_ADDR` | `127.0.0.1:7777` | 监听地址；对外由本机 Nginx/Caddy 反代 |
| `AI_STATION_TOKEN` | 空 | 设置后除 `/api/health` 外均需 `Authorization: Bearer <token>`；**为空时只允许回环地址访问** |
| `AI_STATION_ALLOWED_ORIGINS` | `http://localhost:5173,http://127.0.0.1:5173,tauri://localhost,http://tauri.localhost` | CORS 白名单（逗号分隔） |
| `SERVICES_JSON_PATH` | `/opt/ai-station/services.json` | 服务清单（契约约定的默认位置） |
| `LINKS_JSON_PATH` | `config/links.local.json` | 快捷启动台用户配置（已在 `.gitignore`） |
| `LINKS_EXAMPLE_PATH` | `config/links.example.json` | 配置缺失时的回退样例 |
| `WG_INTERFACE` | `wg0` | 读取 `wg show <if> dump`；需 root 或 `CAP_NET_ADMIN`，否则接口返回带 `error` 的空结果 |
| `WG_PEER_NAMES` | 空 | JSON `{"<公钥>":"ipad"}`，把对端公钥映射成设备名 |
| `SELFTEST_BIN` / `SELFTEST_ARGS` | `selftest` / `--json` | 自检命令；非交互启动时注意 PATH（建议写绝对路径） |
| `SELFTEST_TIMEOUT` | `180s` | 单次自检超时 |
| `DISK_MOUNTS` | `/,/data` | 要展示水位的挂载点（逗号分隔） |

## 设计边界（安全）

- **不提供任何 shell 执行接口**。服务清单里的 `probe` 是历史遗留的 shell 字符串，**不会被执行**；探活只用 `systemctl is-active`（参数固定）与本地 TCP 连接。
- 无端口可探的服务（UDP-only / oneshot）用单元状态作为探活信号；`kind: "cmd"`（`unit` 是命令行）无法验证，会如实显示为未激活。
- `wg show` 第一行含接口私钥，解析后立即丢弃，结构体与 JSON 都没有该字段（单测断言不泄漏）。
- `PUT /api/links` 做结构校验（必填字段、id 唯一、只允许 `http/https`）+ 同目录临时文件原子替换。

## 测试

```bash
go test ./...        # 含契约字段、鉴权、CORS、降级路径
go test -race ./...
```
