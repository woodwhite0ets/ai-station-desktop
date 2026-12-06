# 新机器 5 分钟变成一台 AI 工作站

> 目标：一台刚装好的 Linux（x86_64 / arm64），从「什么都没有」到「桌面端能连上、能看到服务、能跑自检」。

## 一条命令

在**那台 Linux** 上（需 `curl` 或 `wget`、`git`）：

```bash
bash scripts/bootstrap.sh --from-github <owner>/<repo>
```

它就做完了：从公开 Release 下载 `ai-stationd` → 装到 `/usr/local/bin` → 生成配置 → 端口预检 → 注册 systemd → 探活。

- **不需要 GitHub token**：公开仓的 Release 资产匿名可下。
- **不需要自己造令牌**：省略 `--token` 时脚本生成 32 字节随机串（hex）写进配置，**只打印这一次**。
- **默认只监听 `127.0.0.1:7777`**：只有本机（或同机反代）能连，这是安全默认。
- **端口被占用会直接失败**：第 1 步就按 `addr` 试连一次，被别的进程占着就报出占用者（`ss -ltnp` 片段）并**非零退出**，不会把「装好了」误报给你。
- **下载不会静默挂住**：打印「正在下载 …（约 6 MB）」，终端是 tty 时带进度条；
  连接超时 10 秒、单次最长 300 秒（wget 读超时 30 秒、不自己重试），失败隔 2 秒**重试一次**，
  两次都失败才报错，并给出可执行的出路（设 `https_proxy`、用 `AI_STATION_BINARY_URL=file://…` 喂本地文件）。
- **设了代理也能正常重跑**：脚本对**本机回环地址的探测一律绕过代理**（端口预检与第 5 步 `/api/health`
  探活都用 `--noproxy '*'` / 摘掉代理变量），所以 `export http_proxy=… https_proxy=…` 之后重跑不会被
  误判成「端口被别的进程占用」。代理只用在**真正出网**的那一步（从 Release 下二进制），
  你不需要为了跑这个脚本去改或临时清空环境变量。

### 没有 systemd 的机器（容器、WSL 默认、精简发行版）

第 4 步会跳过服务注册，**daemon 不会自动跑起来**，需要你手动前台启动（Ctrl-C 停止，日志就打在这个终端里）：

```bash
sudo /usr/local/bin/ai-stationd --config ~/.config/ai-station/config.json
```

再开一个终端（或把它放后台 `&`），验证：

```bash
curl -s 127.0.0.1:7777/api/health      # 应返回 {"ok":true,...}
```

这种机器上 bootstrap 的收尾会写「装好，但 daemon 还没在跑」而不是「完成」—— 不装假成功。
开机自启需要你自己写 init / 守护脚本（`--no-service` 同理）。

### 要让别的机器连上

第一次装就把监听地址开出来（令牌照样自动生成，务必只放行自己的网段）：

```bash
bash scripts/bootstrap.sh --from-github <owner>/<repo> --addr 0.0.0.0:7777
```

配置已存在时脚本**不覆盖**它；后来想改监听地址，编辑 `~/.config/ai-station/config.json` 的 `addr` 后重启 daemon（有 systemd 时 `sudo systemctl restart ai-stationd`；没有 systemd 时 Ctrl-C 停掉前台那个 `ai-stationd` 再重新启动）。

### 已经有仓库时

```bash
sudo bash scripts/bootstrap.sh                    # 用 dist-bin/ 里的本地二进制
sudo bash scripts/bootstrap.sh --stack orca       # 同上，并套用参考清单
```

脚本做的事（幂等，重复执行安全）：

| 步骤 | 内容 | 失败时 |
|---|---|---|
| 1 环境检查 | 架构、用户、监听地址、令牌、systemd 是否可用，**端口预检**（已有 `ai-stationd` 在应答算幂等，别人占用算失败） | 缺 root 会直接告诉你用 sudo；端口被占报出占用者并**非零退出** |
| 2 装二进制 | 复制到 `/usr/local/bin/ai-stationd`（本地 `dist-bin/` 优先，其次 `--from-github` / `AI_STATION_BINARY_URL`） | 没有二进制会提示先 `just release-daemon`；下到 404 页面会被 ELF 校验拦住 |
| 3 生成配置 | `~/.config/ai-station/{config.json,links.json}`，权限 0600，**已存在不覆盖**；令牌缺失时自动生成并打印一次 | 无 python3 时按同一 schema 直接写 |
| 4 注册服务 | `/etc/systemd/system/ai-stationd.service` + `enable --now` | `--no-service` 或无 systemd 时只打印手动启动命令（daemon 不会自动跑） |
| 5 探活 | 请求 `/api/health`，**必须拿到 `"ok":true` 才算成功** | 脚本启动了 daemon 却探不到：打印 daemon 实际输出（有 systemd → `journalctl`；没有 → 抓一次前台 stderr）并**非零退出**；脚本没启动 daemon 时明说「还没在跑」并给出启动命令 |

常用开关：`--dry-run`（只打印，不需要任何二进制源也能走完）、`--no-service`（容器/无 systemd）、
`--user`、`--addr`、`--token`（不传就自动生成）、`--from-github <owner/repo>`、`--github-tag`、
`--stack <minimal|agent|orca|team|none>`（把参考清单装到 `/etc/ai-station/stacks/` 并写进 `servicesPath`）。
完整帮助：`bash scripts/bootstrap.sh -h`。

## 三种拿到二进制的方式

| 方式 | 命令 | 适用 |
|---|---|---|
| 本地文件（最快） | 把 `dist-bin/ai-stationd-linux-amd64` 拷到机器上，脚本会自动发现 | 能 scp 的同内网机器 |
| GitHub Release（默认） | `--from-github <owner>/<repo> [--github-tag vX.Y.Z]` | 公开仓，**不需要 token、不需要 gh CLI** |
| 直链下载 | `AI_STATION_BINARY_URL=https://.../ai-stationd-linux-amd64` | 内网文件服务 / 自建镜像 |
| 本地文件当直链 | `AI_STATION_BINARY_URL=file:///path/to/ai-stationd` | 已经 scp 上去、不想放 `dist-bin/` |

> **自己的私有 fork** 才需要 `AI_STATION_GITHUB_TOKEN`（会放进 `Authorization` 头）：私有 release 资产不支持匿名 URL。
> 公开仓不要设它 —— 设了反而多一个泄露面。

## 首次体验实测（在一个干净 `debian:12` 里走完整流程后发现的卡点，已全部修掉）

| # | 卡点 | 现象 | 现在 |
|---|---|---|---|
| 1 | 用 `sh` 跑脚本 | `set: Illegal option -o pipefail`，第 10 行就退出 | 检测到非 bash 自动 `exec bash` 续跑 |
| 2 | 机器没有 `curl`/`wget` | 下载失败，提示含糊 | 直接给出 apt / dnf / pacman / apk 四条安装命令 |
| 3 | 从 Release 取二进制 | 早期只能走 `gh` CLI，没装 `gh` 就卡住 | 改成匿名 https 直链，公开仓不需要 `gh` 也不需要 token |
| 4 | 目标目录不存在 | `install: 无法创建普通文件` | 先 `install -d` 建目录 |
| 5 | 装完却以 **64** 退出 | Arch 的 `hostname` 不支持 `-I`，`set -e` 把成功当失败，且打印空 IP | 三级兜底取 IP，赋值不再致命 |
| 6 | 下载到 404 页面 | 327 字节 HTML 被当成二进制装进去 | 校验 ELF 魔数，失败即中止（且不留产物） |
| 7 | 要用户自己造令牌 | 命令里挂 `--token "$(head -c16 /dev/urandom \| base64)"`，照看不懂也照不对 | 省略 `--token` 就自动生成 32 字节 hex，写进配置并只打印一次 |
| 8 | 端口被别的服务占了 | 照常打印「完成」+ exit 0，探活失败只给一条跑不了的 `journalctl -u ai-stationd` | 第 1 步端口预检：报出占用者并非零退出；探活必须拿到 `"ok":true`，否则打印 daemon 实际输出并失败 |
| 9 | 机器没有 systemd | 跳过服务注册后没人启动 daemon，照 README 的 `curl` 直接 connection refused | README / 本文都补了「手动前台启动」分支；脚本收尾改说「装好，但 daemon 还没在跑」而不是「完成」 |
| 10 | 下载 GitHub 资产卡住 | `curl -fsSL` 没超时，光标停住 27 分钟不报错也不会自己失败，只能手动 `kill` | 连接 10s / 单次 300s 超时（wget `--tries=1`），下载前打印开始行、tty 下带进度条，失败重试一次，两次都失败才报错并给代理 / `file://` 本地文件两条出路 |
| 11 | 用户 export 了 `http_proxy` 后重跑 | 回环探活被代理接走 → 代理连不到 `127.0.0.1` → 明明有 daemon 在跑，却被判成「端口被别的进程占用」并 exit 1（同一台机器，不带代理时 exit 0） | 探活一律绕过代理（curl `--noproxy '*'`；wget 分支摘掉 `*_proxy` 变量），代理只留给真正出网的下载 |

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

1. **桌面端填地址**：默认监听 `127.0.0.1:7777` 时只有本机能连；跨机要 `--addr 0.0.0.0:7777` 且放行防火墙。更推荐反代成 https 域名（同源 `/api`，不需要 CORS）。
2. **令牌**：脚本打印的那串（配置里 `token` 字段，文件 0600）。只打印一次，丢了就清空后重跑脚本。
3. **不填任何清单也能用**：daemon 会自动发现 systemd / docker 服务，并跑内置四项自检（磁盘 / 内存 / SSH / 容器运行时）。
4. 想让结果更贴合自己的机器：编辑 `config.json` 的 `servicesPath`（服务清单）和 `selftestBin`（外部自检命令）。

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
| 私有网络回连 | WireGuard 单 UDP 端口 + 设备二维码 | 用 `wg-quick` 手写一份，或上 wg-easy；本仓库不含自动化 |
| 可信 HTTPS | DNS-01 泛域名证书 + 反向代理 | 用你现有 nginx + acme.sh / Caddy；本仓库只要求反代 `/api` |
| 模型网关 / 知识库 | 单独部署的模块 | daemon 只**探活**，不负责部署 |
| 加密备份 | restic + 异地副本 + 恢复演练 | 用 restic 官方文档 + 自己的 systemd timer |
| 项目基线 | `AGENTS.md` + `justfile` + 独立 worktree | 本仓库自己就是模板，直接拿去改 |

## 验证清单（30 秒）

```bash
curl -s 127.0.0.1:7777/api/health            # {"ok":true,...}
curl -s 127.0.0.1:7777/api/services | head   # 有清单用清单，没有自动发现
curl -s 127.0.0.1:7777/api/selftest | head   # 外部命令优先，否则内置四项
# 有 systemd 时再加这一条（没有 systemd 的机器没有 systemctl，直接看前台输出）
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
| `端口 7777 已被占用` | 别的进程已经在 7777 上监听（bootstrap 会贴出 `ss -ltnp` 的占用行）：停掉它，或 `--addr 127.0.0.1:<另一个端口>` |
| `curl` 报 connection refused | 多半是本机没有 systemd，daemon 没被启动：`sudo ai-stationd --config ~/.config/ai-station/config.json` 前台跑起来再试（脚本没启动 daemon 时不会假报「完成」） |
| 下载很慢 / 卡住（GitHub 抽风） | 脚本会在 300 秒内自己失败并重试一次；两次都失败就换路：`export https_proxy=http://<你的代理>:<端口>` 重跑，或用 `AI_STATION_BINARY_URL=file:///path/to/ai-stationd` 直接喂本地文件 |
| daemon 起不来 / 日志在哪 | 有 systemd 时：`journalctl -u ai-stationd -n 50 --no-pager`；没有 systemd 时：没有 `journalctl`，看前台启动那个终端的输出 |
| 桌面端连不上 | 地址是否带端口、防火墙是否放行、daemon 是否绑了 `0.0.0.0` |
| 界面全是「未运行」 | 本机没有 systemd：`/api/services` 会返回 `available:false` 说明 |
| 重启按钮是灰的 | SSH / WireGuard / 网络栈在黑名单里，需到本机终端处理 |
| 装了但开机不自启 | 无 systemd 的系统需要自己写 init 脚本，或改用 `--no-service` + 手动守护 |
