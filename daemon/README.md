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
- **能改系统的只有七个固定动作**（契约 §11，`internal/actions`）：`argv` 全部编译进二进制，调用方只能传动作 id
  且只做枚举查表；不走 shell；`needsRoot` / `localOnly` 的动作只接受本机回环来源（**只要带了代理头就算远程**，
  多值、空值、纯空白都算）；`POST` 还要求 `Content-Type: application/json` + `Origin` 白名单 + `Sec-Fetch-Site`，
  任意网页的简单请求到此为止；同一时刻只跑一个，总预算 300 秒、单步 120 秒、每步只留尾部 8 KiB；
  超时按**进程组** SIGTERM → 宽限期 → SIGKILL（不留持锁的孤儿 `dpkg`）；动作不绑在请求 ctx 上（客户端断开
  不中断装包）；每个动作都必须有能在体检里查到的 `verifyCheckId`，启动时断言，对不上直接起不来。
- **提权通道是「用户一次性授权」，不是 daemon 自己提权**：`enable.privileged`（契约 §11）只**生成**一份精确的
  sudoers 片段（`/etc/sudoers.d/ai-stationd`，0440，只含几条绝对路径命令，没有 `ALL`、没有通配、主机字段绑本机
  主机名），用户自己 `sudo install …` 装一次；之后需要 root 的动作才走 `sudo -n -- <固定 argv>`。本进程**没有**
  任何写 `/etc/sudoers.d` 的代码路径（`go test` 有源码扫描用例守着），也没有 setuid。
- **非 root 且不装规则 = 刻意降级**：推荐按 `packaging/ai-stationd.service` 用工作站用户运行，那时 `install.*` 与
  `enable.autostart` 恒为 `available: false`（`privilege.mode = missing`），只给出可以手工粘贴的命令。想一键装包，
  要么装一次规则，要么用 root 起 daemon。
- **反代部署要配两件事**：转发 `X-Forwarded-For`（否则「只允许本机」的门失效，token 成为唯一防线），
  以及把网页 Origin 写进 `allowedOrigins`（否则所有改状态的接口对浏览器一律 403）。
- **跨站守卫是中间件**（契约 §12）：所有非 GET/HEAD 请求都要求 `Content-Type: application/json` + `Origin`
  在白名单里（不许 `null`）+ `Sec-Fetch-Site` 只能是 `same-origin`/`none`，不只 `/api/actions`。
- 无端口可探的服务（UDP-only / oneshot）用单元状态作探活信号。
- `wg show` 第一行含接口私钥，解析后立即丢弃，结构体与 JSON 都没有该字段（单测断言不泄漏）。
- `PUT /api/links` 校验结构（必填字段、id 唯一、只允许 `http/https`）+ 同目录临时文件原子替换。
- **没有配置就没有能力**：`servicesPath` / `selftestBin` 为空时对应接口返回空结果 + `error` 说明，绝不编造数据。
- `set.token` 的明文 token **只在当次响应的 `secret` 字段出现一次**（配置文件强制 `0600`），日志、审计、
  后续接口都不再出现它。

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
