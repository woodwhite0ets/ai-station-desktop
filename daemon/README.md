# ai-stationd — Linux 守护进程

单二进制、纯 Go 标准库、只读采集 + 一组固定动作。接口契约见 [`../docs/API-CONTRACT.md`](../docs/API-CONTRACT.md)，
配置说明见 [`../docs/CONFIG.md`](../docs/CONFIG.md)。

```bash
go build -o ai-stationd .          # 需要 Go 1.22+（仓库根 .mise.toml 已 pin）
./ai-stationd --init               # 生成 ~/.config/ai-station/{config.json,links.json}
./ai-stationd                      # 默认 127.0.0.1:7777
./ai-stationd --print-config       # 打印生效配置（token 打码）
curl -s 127.0.0.1:7777/api/health
```

## 设计边界

- **不提供任何 shell 执行接口**。服务清单里的 `probe` 是历史遗留的 shell 字符串，**不会被执行**；
  探活只用 `systemctl is-active`（参数固定）与本地 TCP 连接。`kind: "cmd"` 这类无法验证的条目会如实显示为未激活。
- **能改系统的只有六个固定动作**（契约 §11，`internal/actions`）：`argv` 全部编译进二进制，调用方只能传动作 id
  且只做枚举查表；不走 shell；`needsRoot` 的动作只接受本机回环来源（带代理头也算远程）；同一时刻只跑一个，
  总时长 120 秒、单步独立超时、每步只留尾部 8 KiB；每个动作都必须有能在体检里查到的 `verifyCheckId`，
  启动时断言，对不上直接起不来。daemon 自己从不提权（不做 `sudo`）。
- 无端口可探的服务（UDP-only / oneshot）用单元状态作探活信号。
- `wg show` 第一行含接口私钥，解析后立即丢弃，结构体与 JSON 都没有该字段（单测断言不泄漏）。
- `PUT /api/links` 校验结构（必填字段、id 唯一、只允许 `http/https`）+ 同目录临时文件原子替换。
- **没有配置就没有能力**：`servicesPath` / `selftestBin` 为空时对应接口返回空结果 + `error` 说明，绝不编造数据。

## 源码里没有的东西

| 不应出现 | 出现在哪 |
|---|---|
| 个人路径（`/data/...`、`/home/...`） | 使用者自己的 `config.json` |
| 真实域名 / 公网 IP | `allowedOrigins` / 前端设置页 |
| Token / WireGuard 私钥 | `config.json`（0600）或环境变量 |

内置样例（`internal/settings/assets/`）与仓库根的 `config/*.example.json` 必须一致，
`just check` 会校验；改完样例跑 `just sync-assets`。

## 测试

```bash
go test ./...        # 含契约字段、鉴权、CORS、降级路径、配置加载顺序、--init 行为、动作目录与执行面
go test -race ./...
```
