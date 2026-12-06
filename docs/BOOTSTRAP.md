# 新机器 5 分钟变成一台 AI 工作站

> 目标：一台刚装好的 Linux（x86_64 / arm64），从「什么都没有」到「桌面端能连上、能看到服务、能跑自检」。

## 一条命令

在**那台 Linux** 上（先把仓库拷过去，或只拷 `scripts/` 与 `dist-bin/`）：

```bash
sudo bash scripts/bootstrap.sh \
  --addr 0.0.0.0:7777 \
  --token "$(head -c16 /dev/urandom | base64)"
```

仓库已发布二进制时，可以不拷仓库、直接让它下载（arm64 就换成 `-arm64`）：

```bash
export AI_STATION_BINARY_URL=https://github.com/<owner>/<repo>/releases/latest/download/ai-stationd-linux-amd64
sudo -E bash scripts/bootstrap.sh --stack orca --token "$(head -c16 /dev/urandom | base64)"
```

脚本做的事（幂等，重复执行安全）：

| 步骤 | 内容 | 失败时 |
|---|---|---|
| 1 环境检查 | 架构、用户、监听地址、令牌、systemd 是否可用 | 缺 root 会直接告诉你用 sudo |
| 2 装二进制 | 复制到 `/usr/local/bin/ai-stationd`（本地 `dist-bin/` 优先，其次 `AI_STATION_BINARY_URL`） | 没有二进制会提示先 `just release-daemon` |
| 3 生成配置 | `~/.config/ai-station/{config.json,links.json}`，权限 0600，**已存在不覆盖** | 无 python3 时按同一 schema 直接写 |
| 4 注册服务 | `/etc/systemd/system/ai-stationd.service` + `enable --now` | `--no-service` 或无 systemd 时只打印手动启动命令 |
| 5 探活 | `curl` 或 `wget` 请求 `/api/health` | 两种工具都没有时提示用浏览器确认 |

常用开关：`--dry-run`（只打印）、`--no-service`（容器/无 systemd）、`--user`、`--addr`、`--token`、
`--stack <minimal|agent|orca|team|none>`（把参考清单装到 `/etc/ai-station/stacks/` 并写进 `servicesPath`）。

## 三种拿到二进制的方式

| 方式 | 命令 | 适用 |
|---|---|---|
| 本地文件（最快） | 把 `dist-bin/ai-stationd-linux-amd64` 拷到机器上，脚本会自动发现 | 能 scp 的同内网机器 |
| GitHub Release | `--from-github owner/repo [--github-tag v0.3.5]` | 仓库**私有**也行（走已登录的 `gh`） |
| 直链下载 | `AI_STATION_BINARY_URL=https://...\/ai-stationd-linux-amd64` | 公开仓库 / 内网文件服务 |

> 私有仓库的 `releases/latest/download/...` **匿名和带 token 都会 404** —— GitHub 私有资产只能用 API 或 `gh`，所以脚本提供了 `--from-github`。

## 首次体验实测（在一个干净 `debian:12` 里走完整流程后发现的卡点，已全部修掉）

| # | 卡点 | 现象 | 现在 |
|---|---|---|---|
| 1 | 用 `sh` 跑脚本 | `set: Illegal option -o pipefail`，第 10 行就退出 | 检测到非 bash 自动 `exec bash` 续跑 |
| 2 | 机器没有 `curl`/`wget` | 下载失败，提示含糊 | 直接给出 apt / dnf / pacman / apk 四条安装命令 |
| 3 | 私有仓 Release 资产 | 匿名与带 token 都 `404` | 新增 `--from-github`（走已登录 `gh`） |
| 4 | 目标目录不存在 | `install: 无法创建普通文件` | 先 `install -d` 建目录 |
| 5 | 装完却以 **64** 退出 | Arch 的 `hostname` 不支持 `-I`，`set -e` 把成功当失败，且打印空 IP | 三级兜底取 IP，赋值不再致命 |
| 6 | 下载到 404 页面 | 327 字节 HTML 被当成二进制装进去 | 校验 ELF 魔数，失败即中止（且不留产物） |

顺带确认两条「没有也能跑」的路径：**没有 python3** → 按固定 schema 写配置；**没有 systemd** → 跳过服务注册并打印手动启动命令。

## 防火墙（systemd 机器上别忘）

```bash
# Ubuntu/Debian（ufw 若已启用）
sudo ufw allow from 10.0.0.0/24 to any port 7777 proto tcp
# Fedora/Rocky
sudo firewall-cmd --permanent --add-port=7777/tcp && sudo firewall-cmd --reload
```

只给局域网放行即可；要跨网使用请上 WireGuard（1 个 UDP 端口），别把 7777 映射到公网。

## 装完之后

1. **桌面端填地址**：`http://<那台机器IP>:7777`（需要 `--addr 0.0.0.0:7777` 且防火墙放行），或反代后的 https 域名（推荐，同源 `/api`，不需要 CORS）。
2. **不填任何清单也能用**：daemon 会自动发现 systemd / docker 服务，并跑内置四项自检（磁盘 / 内存 / SSH / 容器运行时）。
3. 想让结果更贴合自己的机器：编辑 `config.json` 的 `servicesPath`（服务清单）和 `selftestBin`（外部自检命令）。

## 装什么服务：直接用参考清单

`config/stacks/` 有三份现成清单，按内存和用途选一份，把 `servicesPath` 指过去即可：

| 清单 | 适合 | 组件 |
|---|---|---|
| `stack-minimal.json` | 先跑通控制面 | sshd / caddy / ai-stationd |
| `stack-orca.json` | **以 Orca 为工作台**的常开站（推荐） | orca-serve / ai-stationd / Caddy / 可选网关与向量 |
| `stack-agent.json` | 个人开发者（8–16 GB） | + LiteLLM / Ollama / Qdrant / Open WebUI |
| `stack-team.json` | 团队（32 GB+） | + vLLM / wg-easy / restic 定时器 |

选型理由、替代方案与参考安装命令见 [`STACK.md`](STACK.md)。

## 可选进阶（不属于本仓库的自动化范围）

| 能力 | 做法 | 现状 |
|---|---|---|
| 私有网络回连 | WireGuard 单 UDP 端口 + 设备二维码 | 模板脚本在 ai-station 仓库的 `scripts/setup-wireguard.sh` |
| 可信 HTTPS | DNS-01 泛域名证书 + 反向代理 | 用你现有 nginx + acme.sh / Caddy；本仓库只要求反代 `/api` |
| 模型网关 / 知识库 | 单独部署的模块 | daemon 只**探活**，不负责部署 |
| 加密备份 | restic + 异地副本 + 恢复演练 | 模板脚本在 `scripts/restic-offsite` |
| 项目基线 | `AGENTS.md` + `justfile` + 独立 worktree | 模板在 `templates/` |

## 验证清单（30 秒）

```bash
curl -s 127.0.0.1:7777/api/health            # {"ok":true,...}
curl -s 127.0.0.1:7777/api/services | head   # 有清单用清单，没有自动发现
curl -s 127.0.0.1:7777/api/selftest | head   # 外部命令优先，否则内置四项
systemctl status ai-stationd --no-pager      # 服务在跑
```

## 桌面端连不上时，它会告诉你原因

向导/设置里的「测试连接」会按失败类型给不同的下一步（不用查文档）：

| 现象 | 客户端提示 | 你要做的 |
|---|---|---|
| 端口没开 / daemon 没跑 | 「连不上这台工作站」+ 4 条排查 + `bootstrap` 命令 | 按提示逐条排；或直接复制那条命令去 Linux 上装 |
| daemon 配了 token | 「需要 Bearer Token」 | 把工作站 `config.json` 里的 `token` 填进来 |
| 没设 token 却从别的机器访问 | 「daemon 只允许本机访问」 | 设 token，或走反代让请求从 127.0.0.1 进来 |
| 目标可达但拿不到 JSON | 「这个地址不是 daemon 的接口」 | 检查是否填成前端静态站、反代是否只转了 `/` 没转 `/api` |
| https 页面配 http 地址 | 「浏览器拦下了 http 请求」 | 改成 https，或加反代后用域名 |
| 证书不受信 | 「证书不被信任」 | 换可信证书；局域网可用自建 CA |
| 局域网内超时 | 「请求超时」 | 多为代理/VPN 劫持内网地址（如 Clash TUN），加直连规则或改用 IP |
| 安装版没填地址 | 「安装版必须先填工作站地址」 | 填 `https://你的域名` 或 `http://内网IP:7777` |

## 常见情况

| 现象 | 原因 / 处理 |
|---|---|
| 探活失败但服务在跑 | `--addr` 写成 `0.0.0.0` 时探活会自动改探 127.0.0.1；端口冲突改 `--addr` |
| 桌面端连不上 | 地址是否带端口、防火墙是否放行、daemon 是否绑了 `0.0.0.0` |
| 界面全是「未运行」 | 本机没有 systemd：`/api/services` 会返回 `available:false` 说明 |
| 重启按钮是灰的 | SSH / WireGuard / 网络栈在黑名单里，需到本机终端处理 |
| 装了但开机不自启 | 无 systemd 的系统需要自己写 init 脚本，或改用 `--no-service` + 手动守护 |
