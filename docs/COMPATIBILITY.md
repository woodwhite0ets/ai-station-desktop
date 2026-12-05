# 兼容性

> 「通用」到什么程度，按这张表说，不靠感觉。

## 1. 守护进程 `ai-stationd`

| 平台 | 编译 | 运行 | 说明 |
|---|---|---|---|
| **Linux x86_64 + systemd** | ✅ | ✅ 全功能 | 主要目标平台，也是唯一实测全绿的环境 |
| Linux arm64 | ✅ | 未实测 | 与 amd64 同一套 `/proc` 代码路径 |
| **Linux 无 systemd**（容器、Alpine） | ✅ | ✅ 降级 | 服务状态无法判定时返回 `error` 说明，不假装「全都挂了」（已用容器实测） |
| macOS arm64 / amd64 | ✅ | 部分 | 无 `/proc` → 内存/CPU 负载/开机时长返回 0；无 systemd → 服务状态不可判定；磁盘水位走 `statfs` 正常 |
| FreeBSD | ✅ | 未实测 | 磁盘水位不采集（无 statfs 实现），其余同 macOS |
| Windows | ✅ 编译 | 不适用 | 守护进程面向 Linux；Windows 侧用 Tauri 客户端 |

编译矩阵已实测：`linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`、`windows/amd64`、`freebsd/amd64` 全部能 `go build`。

### 开箱能力（无需配置）

| 能力 | 缺配置时的行为 |
|---|---|
| 服务清单 | 自动发现 systemd + docker（`source: "discovered"`） |
| 自检 | 内置四项检查（磁盘 / 内存 / SSH / 容器运行时） |
| 日志 / 重启 | 只对清单内条目开放；关键通道（ssh、wireguard、网络栈）拒绝重启并说明 |

### 能力按环境降级，且有明确说明

| 缺少的东西 | 表现 |
|---|---|
| `systemctl` | `/api/services` 带 `available: false` + `reason`，条目仍返回；内置自检的 SSH 用例标「跳过」 |
| `wg` 未安装 | `/api/wireguard` 带 `available: false` + `reason: 未安装 wg…` |
| `wg` 无权限 | `/api/wireguard` 带 `available: false` + `reason: 无权读取 wg 状态…` |
| 未配 `servicesPath` / 文件读不到 | 自动发现兜底；发现不到时 `available: false` + `reason` 说明是哪个文件 |
| 未配 `selftestBin` | 跑内置自检（4 项），不是「没有能力」 |
| 非 Linux（无 `/proc`） | 硬件字段返回 0，不伪造读数 |

## 2. 前端 `desktop/`

只依赖浏览器，没有原生运行时依赖，所以比守护进程更通用：

- **目标浏览器**：Chromium 105+ / Edge 105+ / Firefox 121+ / Safari 16.4+（Vite 构建目标 `chrome105`）
- **Tauri 2（Windows 11）**：M3 落地；外壳里没有同源 `/api`，地址来自向导或设置页
- **字体**：`JetBrains Mono` 自带子集（43 KB）；中文衬线走系统字体（Noto Serif CJK / 宋体 / 宋体-简），缺字体时回落系统无衬线，不影响布局
- **探活**：https 页面探测 http 目标会被浏览器当混合内容拦掉 → 标为「未探活」而不是误报红灯

## 3. 已知限制（不装死）

1. **systemd 用户单元**：`kind: "user"` 用 `systemctl --user` 探活，需要用户会话总线。守护进程跑在系统级 unit 且以 root 运行时，`--user` 会失败 → 这类服务请改成 `kind: "system"`，或用用户级 unit 跑守护进程。
2. **WireGuard 状态**：需要 root 或 `CAP_NET_ADMIN`；否则接口返回空列表 + 说明。
3. **`kind: "cmd"` 的服务**（清单里 `unit` 是命令行）无法安全验证，按未激活展示——这是「绝不执行任意 shell」的代价。
4. **macOS/FreeBSD 的硬件水位**不完整（见上表），不要拿它当监控源。
5. **端口默认 7777**：与其他服务冲突时改 `addr`。

## 4. 想让它在新机器上跑起来，最少三步

```bash
ai-stationd --init          # 生成 ~/.config/ai-station/{config.json,links.json}
# 编辑 config.json：servicesPath / selftestBin / token
ai-stationd                 # 默认 127.0.0.1:7777
```

前端打开后走三步向导（连接 → 生成入口 → 完成），地址/令牌/入口都在那里一次配好。
