# AI Station Desktop

> 一台常开的 Linux 当工作站，一台 Windows 当驾驶舱：硬件水位、服务状态、自检结果、常用网页入口都在一个窗口里，服务端一条命令装好。

## 这是什么

**一个 Windows 11 原生的「工作站控制中心」，加一个约 7 MB 的 Linux 守护进程。** 桌面端是 Tauri 2 + React + Tailwind，守护进程 `ai-stationd` 是单文件静态二进制，零运行时依赖。

**装配这一层（M5 只读版）**：`ai-stationd stack plan` 把「一台干净 Linux 该装哪些组件」摊开成有序计划——
默认档 `orca` 就是本产品主张的三件套加控制面：
`ai-stationd`（控制面）+ `orca`（工作台 host）+ `magpie`（模型网关）+ `openviking`（知识库）；
`ai-stationd stack status` 如实报每个组件现在装没装。

**一句实话**：默认档四件**全部可以从公开渠道自动装配**——控制面与本产品（GitHub Release 的
`ai-stationd` 静态二进制）、Orca 工作台（`stablyai/orca` 的 server tarball）、Magpie 网关
（`yetone/magpie` 的 linux 二进制）、知识库（`uv tool install openviking`）。
**想在本机跑模型**不是默认路径：那要 `--stack models`（Ollama / Qdrant / LiteLLM / Open WebUI），需要 GPU 或够用的内存；
另有 `expose`（Caddy 反代 + HTTPS）与 `backup`（restic）两个加项档。
配方是数据不是脚本（installer 七种枚举，仍无 shell 字符串，包名走白名单形状校验），怎么搭配见
[`docs/STACK-CONTRACT.md`](docs/STACK-CONTRACT.md)；真的按计划装（`apply`）是下一步 M6。

**两件容易踩的事写在这里**：① 验收不只看到「端口有人应达」——`openviking` 与 `orca` 的判据是
`http` + `bodyContains`（`"healthy":true` / `Orca Web`），`tcp` 只当次要判据；② 给组件判定「装没装」时
不能只靠 PATH：`detect` 同时写绝对路径候选（支持 `~`），否则 unit 的 PATH 不全时会把装好的东西报成没装。
用户目录（`--recipes`）加的配方不能写 `verify.kind=command`——那个执行口只对内建配方开。

**它解决一件很具体的事**：家里或办公室那台常开的 Linux 上跑着一堆东西（SSH、容器、模型网关、知识库、反向代理……），你想知道「谁在线、还剩多少磁盘、昨天那次自检过没过、nginx 最近报什么错」时，得挨个 `ssh` 上去敲 `systemctl` / `docker ps` / `journalctl`。这个项目把它们收进一个窗口。

**跑起来长这样**：装完客户端，向导里填地址和令牌，总览页显示多站条（连了几台、谁在线）、CPU/内存/磁盘水位、服务矩阵、AI 工具就绪面板；点任意服务看最近日志，按白名单重启。

## 最快上手

**1. Linux 工作站** —— 在要当工作站的那台 Linux 上（需要 `curl` 或 `wget`、`git`、`sudo`；Debian/Ubuntu 上是 `sudo apt-get update && sudo apt-get install -y curl git sudo`）：

```bash
git clone https://github.com/woodwhite0ets/ai-station-desktop.git && cd ai-station-desktop
sudo bash scripts/bootstrap.sh --from-github woodwhite0ets/ai-station-desktop
#   默认只监听 127.0.0.1:7777（仅本机可访问）；要让另一台机器上的客户端连上，
#   第一次装就加上 --addr 0.0.0.0:7777，见下面「进阶：跨机访问」
```

下载静态二进制 → 装到 `/usr/local/bin/ai-stationd` → 生成配置 → 注册 systemd → 探活，全程幂等。
**访问令牌自动生成（32 字节随机），脚本只打印这一次，请立刻存好** —— 客户端连接时要用。

**如果这台机器没有 systemd**（容器、WSL 默认、部分精简发行版），bootstrap 第 4 步会跳过服务注册 —— **daemon 不会自动跑起来**，需要你手动启动（前台运行，Ctrl-C 停止；日志就打在这个终端里）：

```bash
sudo /usr/local/bin/ai-stationd --config ~/.config/ai-station/config.json
```

再开一个终端（或把它放到后台 `&`），然后验证：

```bash
curl -s 127.0.0.1:7777/api/health      # {"ok":true,...}
```

有 systemd 的机器上跳过手动启动这一步，直接把最后一条 `curl` 敲下去即可。没有 systemd 时 bootstrap 收尾会前台跑 3 秒做冒烟测试（确认二进制真能监听，你会先看到一段 daemon 日志），然后明说「装好，但 daemon 还没在跑」——不会把没起来的情况报成「完成」。

**装完连不上时**：

- **有 systemd 时**看服务日志：`sudo journalctl -u ai-stationd -n 50 --no-pager`（`sudo systemctl status ai-stationd --no-pager` 看进程状态）。
- **没有 systemd 时**没有 `journalctl`：直接看上面手动启动那条命令的终端输出，daemon 的日志全打在那里。
- **端口被占用**：bootstrap 会当场报出占用者并以非零码退出；先停掉占着 7777 的服务，或换端口（首次安装加 `--addr 127.0.0.1:<另一个端口>`；已装过就改 `~/.config/ai-station/config.json` 的 `addr` 再重启）。

**2. Windows 客户端** —— 打开 [Releases](../../releases) 页面，下载最新的
`AI.Station_<version>_x64-setup.exe`（NSIS 安装包，< 10 MB）装上。

> **文件名里的点是正常的**：产物名来自 `tauri.conf.json` 的 `productName`（`AI Station`，带空格），本地 `target/` 里叫 `AI Station_<version>_x64-setup.exe`；GitHub 上传资产时会把空格显示成点，所以 Release 页上是 **`AI.Station_...`**。两个名字指的是同一个文件，在 Release 页搜索/复制请用点号那个。

Windows 安装包目前**没有代码签名**。首次运行时 Windows SmartScreen 会提示「已保护你的电脑」，点「更多信息」→「仍要运行」即可。介意的话可以用 Release 页的 `SHA256SUMS.txt` 校验下载是否完整（下载到同一目录后跑，全部通过才算完整）：

```bash
sha256sum -c SHA256SUMS.txt
```

为什么没签名：代码签名证书需要企业身份验证与年费，项目目前以 MIT 开源形式发布，接受这个取舍。

首次启动走三步向导：工作站地址填 `http://10.0.0.10:7777`（换成你 Linux 的内网 IP）+ 第 1 步那串令牌 → 从服务清单勾选生成入口（默认不勾，追加不覆盖）→ 完成。跳过也行，界面先以离线样例预览。

## 能力一览

- **极简高颜值 Windows 原生应用**：Win11 Mica 半透明侧边栏、无边框标题栏、系统托盘红绿灯状态、原生通知。
- **一键直达网页启动台（Quick Links）**：把工作站常用 Web 入口（项目预览、监控面板、云控制台、自定义书签）收拢成可配置卡片，支持分组、一键默认浏览器打开、状态绿点探活与快捷键。
- **实时工作站驾驶舱**：硬件水位（CPU/内存/磁盘）、核心服务探活、`selftest` 一键自检。
- **安全模型**：daemon 只读采集系统状态；写操作只有两个受控面 —— 你自己的快捷入口清单 `links.json`，和重启白名单内服务的动作目录（动作 `argv` 固定编进二进制，URL 里的 id 只做清单查表，不拼 shell）。详见 [`SECURITY.md`](SECURITY.md)。

## 进阶：跨机访问

daemon 默认绑 `127.0.0.1:7777`，只有本机能连，也不强求令牌。要让别的机器连上，把它显式开出来：

```bash
sudo bash scripts/bootstrap.sh --from-github woodwhite0ets/ai-station-desktop --addr 0.0.0.0:7777
```

**开全网卡就必须有令牌** —— 不带 `--token` 时脚本会自动生成一个 32 字节随机令牌并写进配置（0600），只打印这一次。
配置已存在时脚本不覆盖它；想改监听地址，编辑 `~/.config/ai-station/config.json` 的 `addr` 后重启 daemon：有 systemd 时 `sudo systemctl restart ai-stationd`，没有 systemd 时 Ctrl-C 停掉前台那个 `ai-stationd` 再用同样的命令启动。

防火墙只放行你自己的网段：

```bash
# Ubuntu/Debian（ufw 若已启用）
sudo ufw allow from 10.0.0.0/24 to any port 7777 proto tcp
# Fedora/Rocky
sudo firewall-cmd --permanent --add-port=7777/tcp && sudo firewall-cmd --reload
```

**不建议把 7777 映射到公网。** 跨网使用走 WireGuard 单 UDP 端口，或按下一节反代成 https 域名。

## 手动步骤（想自己控制时用）

```bash
cd daemon && go build -o ai-stationd .            # Go 1.22+；仓库根 .mise.toml 已 pin
./ai-stationd --init                              # 生成 ~/.config/ai-station/{config.json,links.json}
$EDITOR ~/.config/ai-station/config.json          # 填 servicesPath / selftestBin / token / addr
./ai-stationd                                     # 默认 127.0.0.1:7777
curl -s 127.0.0.1:7777/api/health
```

**一切按机器配置，源码里没有任何个人路径 / 域名 / IP / Token**：

- 服务清单：`config/services.example.json` 是模板，复制到你自己的位置并改 `servicesPath`
- 自检命令：`selftestBin` 留空则 `/api/selftest` 如实返回「未配置」，不会假装跑了
- 未配置项一律返回空列表 + `error` 说明，不崩、不编
- 配置优先级：内置默认值 < 配置文件 < 环境变量（完整说明见 [`docs/CONFIG.md`](docs/CONFIG.md)）

生产常驻：`packaging/ai-stationd.service`（systemd 模板）。`bootstrap.sh` 的三种二进制来源（本地 `dist-bin/` / `--from-github` / `AI_STATION_BINARY_URL`）与全部开关见 [`docs/BOOTSTRAP.md`](docs/BOOTSTRAP.md)。

## 前端开发

```bash
cd desktop && npm install
npm run dev        # http://127.0.0.1:4190，/api 由 vite 代理到 daemon
npm run build      # tsc --noEmit + vite build
```

打开即播**像素企业标开机动画**：自上而下的噪声扫描把 60×42 像素标「解析」出来，随后对角线扫光提亮，结束后淡出进入驾驶舱（`?noboot` 跳过；`prefers-reduced-motion` 只显示终态静帧）。

## 对外访问（同源反代，免 CORS）

前端默认按**同源 `/api`** 请求，不写死任何 `host:port`：

```nginx
location /api/ { proxy_pass http://127.0.0.1:7777; proxy_set_header Host $host; }
location /     { proxy_pass http://127.0.0.1:4190; proxy_set_header Host $host; }   # 前端静态站
```

本机开发时 `/api` 由 vite 代理（目标可用 `AI_STATION_API` 覆盖）；Tauri 外壳或跨机直连时在向导/设置页填完整地址（如 `https://station.example.com`）。地址、令牌、入口都从这里统一配置，改完随时可在「设置 → 重新运行向导」重来。

## 界面

- 3 个页面：总览 / 自检 / 设置；左侧栏显示连接状态（LIVE / MOCK / LOCAL）
- 总览顶部是一条**多站条**：当前连了几台、谁在线、一键切换；要看细节再点开，不占主视觉
- **AI 工具就绪**面板：左栏工作站、右栏本机，逐项显示 AI agent / 运行时 / 本地模型是否安装（含版本）
- **本机模式**：只在自己的笔记本上当启动台用，不连工作站也不显示假指标（向导里可直接选）
- 服务矩阵点任意一行 → 查看最近日志（`journalctl` / `docker logs`）、按白名单重启（SSH / WireGuard / 网络栈被拒绝并说明原因）
- **常用网页启动台**：分组卡片、`Ctrl+1..9` 直达、增删改、拖拽排序；离线改动存本机，连上 daemon 后原子写回
- 默认链接直接读 `config/links.example.json`（编译进 daemon 的样例同源，`just check` 校验一致），前端不另抄一份
- 视觉令牌对齐木白官网深色版：墨黑底 `#0d0f11`、银灰强调 `#a9bcc3`、青绿信号色 `#7fcbb9`、零圆角、1px 线、mono 元数据（见 `docs/ARCHITECTURE.md` 第 4.1 节）

## 发版

```bash
git tag vX.Y.Z && git push origin vX.Y.Z    # 触发 .github/workflows/release.yml
```

产出（挂在 GitHub Release 上）：`ai-stationd-linux-{amd64,arm64}`（静态二进制，版本号由 tag 注入）
+ `AI.Station_<version>_x64-setup.exe`（Windows 原生编译的 NSIS 安装包；`tauri.conf.json` 的 `productName` 是带空格的 `AI Station`，本地产物叫 `AI Station_...`，GitHub 上传时把空格显示成点，Release 上是 `AI.Station_...`）
+ `SHA256SUMS.txt`（上面全部资产的校验和，`sha256sum -c SHA256SUMS.txt` 可直接验）。
也可以 Actions → release → Run workflow 手动演练流水线。本地等价命令：`just release-daemon`（双架构二进制）+ `just check`（发版前守门）。

## 文档索引

1. [`AGENTS.md`](AGENTS.md) — 施工红线与验证要求（改代码前先读）
2. [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — 完整架构、UI 视觉规范与 M1–M4 分步施工清单
3. [`docs/API-CONTRACT.md`](docs/API-CONTRACT.md) — `daemon/` 与 `desktop/` 的唯一接口契约
4. [`docs/BOOTSTRAP.md`](docs/BOOTSTRAP.md) — 一键引导的全部参数、三种二进制来源、实测卡点与排错表
5. [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md) — 支持哪些平台、缺什么能力时怎么降级
6. [`docs/CONFIG.md`](docs/CONFIG.md) — 守护进程配置项与部署形态
7. [`docs/SCENARIOS.md`](docs/SCENARIOS.md) — 按「几台机器 / 什么配置 / 要不要本地模型」选方案（S1–S6）
8. [`docs/STACK.md`](docs/STACK.md) — 参考技术栈（选型 / 替代项 / 参考安装命令 / 资源脚印）
9. [`config/links.example.json`](config/links.example.json) — 网页快捷启动器初始模板
10. [`CONTRIBUTING.md`](CONTRIBUTING.md) — 怎么跑 `just check`、PR 的几条规矩
11. [`SECURITY.md`](SECURITY.md) — 怎么报漏洞，以及本项目的安全模型

## 从自己的 fork 下载

上面的安装路径走公开 Release，**不需要任何 GitHub token**。只有当你把仓库 fork 成私有仓、要从那个私有仓的 Release 取二进制时，才需要令牌：

```bash
export AI_STATION_GITHUB_TOKEN=<一个有 repo 读权限的 token>   # 仅私有 fork 需要
sudo -E bash scripts/bootstrap.sh --from-github <你>/<你的私有 fork> --github-tag vX.Y.Z
```

（私有 release 资产不支持匿名 URL，脚本会把令牌放进 `Authorization` 头。）

## 许可

[MIT](LICENSE) © 2026 AI Station Contributors
