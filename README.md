# AI Station Desktop

Windows 11 原生 AI 工作站控制中心（**Tauri 2 + React + Tailwind + Linux 轻量守护进程 `ai-stationd`**）。

## 核心定位
- **极简高颜值 Windows 原生应用**：安装包 < 10 MB，支持 Win11 Mica 半透明侧边栏、无边框标题栏、系统托盘红绿灯状态、原生通知。
- **一键直达网页启动台（Quick Links）**：把工作站常用 Web 入口（Orca、Magpie、硬件监控、项目预览、云控制台、自定义书签）收拢成可配置卡片，支持分组、一键默认浏览器打开、状态绿点探活与快捷键。
- **实时工作站驾驶舱**：硬件水位（CPU/内存/磁盘）、核心服务探活、`selftest` 一键自检。

## 上手

### 0. 新机器一条命令（推荐）

```bash
sudo bash scripts/bootstrap.sh --addr 0.0.0.0:7777 --token "$(head -c16 /dev/urandom | base64)"
```

装二进制 → 生成配置 → 注册 systemd → 探活，全程幂等；详细说明见 [`docs/BOOTSTRAP.md`](docs/BOOTSTRAP.md)。
安装版客户端首次启动的「连接」步骤里也有这条命令的复制入口。

### 1. 守护进程（手动步骤，想自己控制时用）

```bash
cd daemon && go build -o ai-stationd .            # Go 1.22+；仓库根 .mise.toml 已 pin
./ai-stationd --init                              # 生成 ~/.config/ai-station/{config.json,links.json}
$EDITOR ~/.config/ai-station/config.json          # 填 servicesPath / selftestBin / token
./ai-stationd                                     # 默认 127.0.0.1:7777
curl -s 127.0.0.1:7777/api/health
```

**一切按机器配置，源码里没有任何个人路径 / 域名 / IP / Token**：

- 服务清单：`config/services.example.json` 是模板，复制到你自己的位置并改 `servicesPath`
- 自检命令：`selftestBin` 留空则 `/api/selftest` 如实返回「未配置」，不会假装跑了
- 未配置项一律返回空列表 + `error` 说明，不崩、不编
- 配置优先级：内置默认值 < 配置文件 < 环境变量（完整说明见 [`docs/CONFIG.md`](docs/CONFIG.md)）

生产常驻：`packaging/ai-stationd.service`（systemd 模板）。

### 2. 前端（浏览器先跑通，M2）

首次打开会走**三步向导**：连接工作站（同源 / 自填地址 + Token，一点即测）→ 从服务清单勾选生成入口（默认不勾，追加不覆盖）→ 完成。跳过也行，界面先以离线样例预览。



```bash
cd desktop && npm install
npm run dev        # http://127.0.0.1:4190，/api 由 vite 代理到 daemon
npm run build      # tsc --noEmit + vite build
```

打开即播**像素企业标开机动画**：自上而下的噪声扫描把 60×42 像素标「解析」出来，随后对角线扫光提亮，结束后淡出进入驾驶舱（`?noboot` 跳过；`prefers-reduced-motion` 只显示终态静帧）。

### 3. 对外访问（同源反代，免 CORS）

前端默认按**同源 `/api`** 请求，不写死任何 `host:port`：

```nginx
location /api/ { proxy_pass http://127.0.0.1:7777; proxy_set_header Host $host; }
location /     { proxy_pass http://127.0.0.1:4190; proxy_set_header Host $host; }   # 前端静态站
```

本机开发时 `/api` 由 vite 代理（目标可用 `AI_STATION_API` 覆盖）；Tauri 外壳或跨机直连时在向导/设置页填完整地址。地址、令牌、入口都从这里统一配置，改完随时可在「设置 → 重新运行向导」重来。

### 4. 界面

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
git tag v0.4.0 && git push origin v0.4.0    # 触发 .github/workflows/release.yml
```

产出（挂在 GitHub Release 上）：`ai-stationd-linux-{amd64,arm64}`（静态二进制，版本号由 tag 注入）
+ `AI Station_<version>_x64-setup.exe`（Windows 原生编译的 NSIS 安装包）。
也可以 Actions → release → Run workflow 手动演练流水线。

> 仓库：`woodwhite0ets/ai-station-desktop`（私有）。最近一次成功发版：`v0.3.5`，
> 资产含 `ai-stationd-linux-{amd64,arm64}` 与 `AI.Station_0.3.5_x64-setup.exe`。
> 本地等价命令：`just release-daemon`（双架构二进制）+ `just check`（发版前守门）。

## 开源前必做（当前仓库为私有）

- [ ] **重写历史**：早期 `AGENTS.md` 的示例里出现过真实域名（当前提交已泛化，历史提交仍在）；
      公开前用 `git filter-repo --replace-text` 清掉，再 force-push（会改写 tag 指向，需同步重建 release）
- [ ] 全仓再跑一次隐私扫描：真实域名 / 公网 IP / 个人路径 / token / WireGuard 私钥
- [ ] 确认 `config/` 下只有 `*.example.json`（用户配置 `links.json`、`config.json` 从不入库）
- [ ] 确认 README 的截图与示例都是占位数据（`docs/STACK.md` 的版本号表是公开信息，可保留）
- [ ] LICENSE（MIT）与 `AGENTS.md` 的红线一致

## 给实现模型（DeepSeek 等）的入口
动手前按顺序读：
1. [`AGENTS.md`](AGENTS.md) — 施工红线与验证要求
2. [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — 完整架构、UI 视觉规范与 M1–M4 分步施工清单
3. [`docs/API-CONTRACT.md`](docs/API-CONTRACT.md) — `daemon/` 与 `desktop/` 的唯一接口契约
4. [`docs/COMPATIBILITY.md`](docs/COMPATIBILITY.md) — 支持哪些平台、缺什么能力时怎么降级
5. [`config/links.example.json`](config/links.example.json) — 网页快捷启动器初始模板
6. [`docs/CONFIG.md`](docs/CONFIG.md) — 守护进程配置项与部署形态
7. [`docs/SCENARIOS.md`](docs/SCENARIOS.md) — 按「几台机器 / 什么配置 / 要不要本地模型」选方案（S1–S6）
8. [`docs/STACK.md`](docs/STACK.md) — 参考技术栈（选型 / 替代项 / 参考安装命令 / 资源脚印）
