# AI Station Desktop — 架构设计与施工手册

> 本文档面向实现者（DeepSeek / 其他编码 Agent），定义了完整技术栈、目录结构、视觉规范与分步里程碑。**请严格按 M1 → M2 → M3 → M4 顺序推进。**

---

## 1. 总体架构（双端解耦）

```text
┌──────────────────────────────────────────────────────────┐
│  Windows 11 原生应用 (desktop/: Tauri 2 + React + Tailwind)│
│  - 无边框暗黑 UI + Win11 Mica 侧边栏 + 系统托盘红绿灯      │
│  - 常用网页启动台 (Quick Links: 一键打开/探活/编辑/快捷键)  │
│  - 驾驶舱 / WireGuard 设备 / AI 代理 / 项目 / 自检与备份   │
└─────────────────────────┬────────────────────────────────┘
                          │ HTTP JSON + SSE/WS（走内网或 WireGuard，带 Bearer Token）
                          ▼
┌──────────────────────────────────────────────────────────┐
│  Linux 轻量守护进程 (daemon/: Go 单二进制 ai-stationd)     │
│  - 默认监听 127.0.0.1:7777（由本机 Nginx/Caddy 反代）      │
│  - 读取系统硬件、systemd/docker 状态、wg show、selftest    │
│  - 只执行白名单只读探活与安全动作，绝不暴露任意 shell 执行  │
└──────────────────────────────────────────────────────────┘
```

---

## 2. 技术栈（固定，勿随意替换）

| 层 | 选型 | 理由 |
|---|---|---|
| **Windows 客户端外壳** | **Tauri 2 (Rust)** + `tauri-plugin-opener` + `tauri-plugin-notification` + 系统托盘 | 安装包 6–10MB，内存 ~40MB，原生 Win11 Mica/托盘/通知 |
| **前端 UI** | **React 19 + TypeScript + Vite + Tailwind CSS v4 + Lucide Icons** | 生态最稳，DeepSeek 生成质量最高，Tailwind 精准控暗黑细节 |
| **Linux 守护进程** | **Go 1.22+**（标准库 `net/http` + 少量轻量依赖） | 单二进制零运行时依赖，常驻内存 < 25MB，交叉编译极简 |
| **打包发布** | **GitHub Actions (`windows-latest`)** | 自动产出 `AI.Station_<version>_x64-setup.exe` / `.msi` 与 Linux `ai-stationd`（Release 上是点号名；本地产物来自 `productName`，是带空格的 `AI Station_...`） |

---

## 3. 目标目录结构

```text
ai-station-desktop/
├── daemon/                      # Linux Go 守护进程 (M1)
│   ├── go.mod
│   ├── main.go                  # 监听配置、Bearer Token 鉴权、CORS、路由
│   └── internal/
│       ├── sysinfo/             # CPU、内存、GPU、磁盘水位采集
│       ├── services/            # 读 services.json + systemd/docker 状态探测
│       ├── wireguard/           # 解析 wg show 握手时间与流量
│       ├── selftest/            # 异步/同步跑自检命令（--json）
│       ├── links/               # 读写用户自定义快捷网页链接 JSON
│       └── settings/            # 配置加载（默认值 → 配置文件 → 环境变量）+ --init 模板
├── desktop/                     # Windows Tauri 2 客户端 (M2-M4)
│   ├── package.json
│   ├── src/
│   │   ├── api/client.ts        # 强类型 API 客户端（对接 docs/API-CONTRACT.md）
│   │   ├── components/
│   │   │   ├── Sidebar.tsx      # 左侧导航 + 连接状态指示灯
│   │   │   ├── QuickLinks.tsx   # 常用网页启动台（支持分组/绿点探活/增删改/一键打开）
│   │   │   ├── MetricRing.tsx   # CPU/内存/磁盘精致环形图
│   │   │   └── QrModal.tsx      # WireGuard / Orca 二维码弹窗
│   │   └── pages/
│   │       ├── Overview.tsx     # 驾驶舱（快捷网页 + 硬件水位 + 核心服务矩阵）
│   │       ├── Network.tsx      # WireGuard 在线设备 + 证书状态
│   │       ├── Projects.tsx     # 项目基线 + 一键 just check
│   │       ├── Health.tsx       # 28 项 selftest 可视化 + 备份状态
│   │       └── Settings.tsx     # 工作站地址/Token 配置 + 快捷链接管理
│   └── src-tauri/
│       ├── Cargo.toml
│       ├── tauri.conf.json      # 无边框窗口、托盘配置、Win11 图标
│       └── src/main.rs          # 系统托盘菜单、全局快捷键、原生打开外部链接
├── config/
│   └── links.example.json       # 默认快捷网页配置样例
├── .github/workflows/
│   └── release.yml              # 自动编译 Windows .exe 与 Linux daemon (M4)
└── docs/
    ├── ARCHITECTURE.md          # 本文档
    └── API-CONTRACT.md          # 唯一前后端接口契约
```

---

## 4. UI 视觉规范（Linear / Raycast 暗黑极客风）

- **配色系统（禁止纯黑 `#000` 和刺眼纯白背景）**：
  - 主背景：`#0B0D12`；侧边栏：`#0F1219`（Win11 开启 Mica / 半透明质感）
  - 卡片底色：`#151923`；卡片边框：`1px solid rgba(255,255,255,0.07)`；Hover 边框：`rgba(99,102,241,0.45)`
  - 主文字：`#F3F4F6`；次文字：`#9CA3AF`；强调色：Indigo `#6366F1` / Cyan `#22D3EE`
  - 状态色：在线 `#10B981`（带柔和外发光 `shadow-[0_0_8px_#10B981]`）、警告 `#F59E0B`、故障 `#EF4444`
- **字体**：正文字体 `Inter / Microsoft YaHei UI`，数字/端口/延迟/SHA 全部用 `JetBrains Mono` 等宽字体（`tabular-nums` 防止刷新抖动）。
- **核心亮点模块：常用网页启动台（Quick Links）**：
  - 置顶显示在「驾驶舱」首页最显眼位置，按分组（如「工作站核心」「常用外部站点」）展示精致圆角卡片；
  - 每张卡片含：Lucide 图标 + 名称 + 一句话说明 + 右上角实时绿/红探活灯 + 快捷键角标（`Ctrl+1`..`Ctrl+4`）；
  - 点击卡片调用 Tauri `opener::open_url` 直接在 Windows 默认浏览器打开；
  - 支持在界面里直接 **添加 / 编辑 / 删除 / 拖拽排序** 自定义网页链接，持久化到本地或同步到 `daemon`。

### 4.1 视觉校准（2026-12-06，业主确认）

原第 4 节参考 Linear / Raycast 的「暗黑极客」质感，现**改为与木白官网深色版同一套语言**。本节与第 4 节正文冲突时（尤其状态色 `#10B981 / #F59E0B / #EF4444`），一律以本节为准：

- **令牌**：底色 `#0d0f11`、面板 `#111518`、主文字 `#e8edee`、次文字 `#a2adb0`、弱文字 `#8e999d`；边框 `1px rgba(255,255,255,0.07)`（hover `0.14`）；强调银灰 `#a9bcc3`；唯一信号色青绿 `#7fcbb9`；危险色 `#e08a76`。
- **形态纪律**：零圆角（`border-radius: 0`），只有可点元素切 8px 角；不用阴影、不用大圆角卡片；面板带左上/右下 L 形裁切角标；元数据（编号 / 单位 / 端口 / 延迟 / 状态）一律等宽 `JetBrains Mono` + `tabular-nums`；标题与导语用 300 字重衬线（本机 `Noto Serif CJK SC` → Windows 宋体 → mac 宋体-简）。
- **开机动画**：沿用木白官网首屏的 canvas 星点栅格 + 60×42 像素企业标（`PIXEL_MARK`）——自上而下的噪声扫描把标识「解析」出来，随后对角线扫光持续提亮，结束后整层淡出。开机页把标识亮度抬一档（整屏近黑时需要），形状 / 抖动 / 扫描规则不变；`prefers-reduced-motion` 只画终态静帧。
- **禁用**：默认浏览器原生控件外观、刺眼纯白背景、圆角+阴影堆叠的「AI 模板」观感。

---

## 5. 分步施工里程碑（给 DeepSeek 按步执行）

### M1：Linux 守护进程 `daemon/`
- 实现 `docs/API-CONTRACT.md` 中全部只读接口（`/api/health`、`/api/overview`、`/api/services`、`/api/wireguard`、`/api/selftest`、`/api/links`）。
- 带 `AI_STATION_TOKEN` Bearer 鉴权（未配置时仅允许 `127.0.0.1` 访问），带单测（`go test ./...` 必须通过）。
- **配置按机器来**：`--init` 生成 `~/.config/ai-station/config.json`；加载顺序「默认值 → 配置文件 → 环境变量」；源码里不得出现个人路径/真实域名/IP/Token（见 `docs/CONFIG.md`）。
- **验收**：全新机器上 `--init` → 改配置 → 启动，`curl` 全部接口返回符合契约的 JSON；未配置项返回空结果 + `error` 说明而不是报错。

### M2：Windows 前端 UI + 网页启动台 `desktop/`（纯 Web 先跑通）
- 初始化 Vite + React + TypeScript + Tailwind v4。
- 实现 5 个页面 + 侧边栏 + **Quick Links 网页启动台（支持增删改 + 本地持久化 + 离线 Mock 模式，没连 daemon 也能预览完整精美界面）**。
- 开机动画与视觉令牌按第 4.1 节落地（像素企业标 + 扫描解析，零圆角 + 1px 线 + mono 元数据）。
- **首次进入向导**：连接（同源/自填地址 + Token，即时测试）→ 生成入口（按服务清单勾选，`http://主机:端口`，默认不勾、只追加）→ 完成摘要；地址/令牌/入口三件事一次配好，设置页可重跑。
- **验收**：`npm run build` 零报错，浏览器打开即可看到暗黑高颜值界面与可点击网页卡片。

### M3：Tauri 2 原生外壳封装
- 初始化 `src-tauri/`，接入 Win11 无边框标题栏 + Mica 材质 + 系统托盘（绿/黄/红状态图标 + 右键快捷菜单）+ `tauri-plugin-opener` 一键开外部网页 + 原生桌面通知。
- **验收**：`cargo check` 通过。

### M4：自动化构建与发布
- 编写 `.github/workflows/release.yml`，在 `windows-latest` 上自动构建 `.exe` / `.msi` 安装包，在 `ubuntu-latest` 上编译 `ai-stationd`。
- **验收**：推送 tag 后自动产出可直接双击安装的 Windows 安装包。

### M5：装配计划（`recipes/` + `stack plan|status`）
- 契约见 `docs/STACK-CONTRACT.md`：组件配方（`recipes/<id>.json`）+ 档位（`recipes/stacks/<id>.json`）+ agent 配置（`agents/<id>.json`），默认档 `orca` = orca / magpie / kb 三件。
- `ai-stationd stack list|plan|status`：**只读**。`plan` 出有序步骤（体积/端口/权限/验收），`status` 如实报每个组件装没装。
- 配方是数据不是脚本：安装器只有 `package` / `release-binary` / `docker-image` / `paths` / `manual` 五种枚举，卸载另有 `templates`（只删我们放进去的模板，目录永不删）；配方里没有 shell 字符串。
- 同一份数据的只读 HTTP 面：`GET /api/stack`（计划）与 `GET /api/stack/status`（现状 + 验收结论），形状见 `docs/API-CONTRACT.md` §13；`status` 带 10 秒缓存，`plan` 不缓存。CLI 与 HTTP 共用 `BuildPlan` / `recipeStatus` / `Verify`，不各算一遍。
- **验收**：`ai-stationd stack plan` 打印 3 步（orca → magpie → kb）且依赖有序；`stack status` 在没装组件的机器上全部如实报未安装；`stack uninstall` 只预览、不删任何东西；两个 HTTP 端点形状与 §13 一致；`go test ./...` 绿。

### M6（已落地）：受控执行 `stack apply`
- 一次性提权会话逐 step 执行（幂等、可续跑、下载带超时/重试/`file://` 兜底），装完写服务清单并跑 `verify`。
- **验收**：干净 `ubuntu:24.04` 容器里从零装到 `stack status` 全 ✓、`verify` 全过、`/api/services` 全部可见。

### M7（只读版已落地）：桌面端「装配」页
- 侧栏「装配」：档位选择（`GET /api/stack` 的 `availableStacks`，与计划同一次请求）→ 计划表（同一响应的 `steps`，点一行展开验收判据）→ 现状明细（`GET /api/stack/status`，证据原文 + 逐条 verify），附「复制计划为纯文本」；06 执行区给「复制装配命令」。
- **装配执行不在应用内发起**：界面给一条可复制的 `ai-stationd stack apply --stack <id>` 命令（另附 `--dry-run` 预览版），由用户在工作站上执行；页面上没有任何会动系统的操作。应用内一键装配（需要一个带进度、可取消、能续跑的任务系统）属于 M8。
- 降级四种（都可达）：旧 daemon（`404`，ServeMux 纯文本 → 认成「没有装配接口」）、配方不合法（`400`，含**用户配方带 `command` 判据**，显示 daemon 原文）、连不上 / 本机模式（复用 `failures.ts` 口径，不放假数据）、一个档位都没有（`200` + `availableStacks: []`，显示「没有找到任何档位」）。
- 交互纪律：切档位时旧请求作废（generation），**高亮只认数据里生效的档位**（点了还没回来的那枚显示「载入中」）；请求失败**不清场**，上一次的档位清单与计划留在屏幕上，选择器永远是可点的出口；不认识的档位自动回默认档并说明。

---

## 6. 后端通用化补强规范（跨 Linux 发行版开箱即用）

在 M1 已有 `--init` 配置化基础上，为确保任何用户装在 Ubuntu / Debian / Arch / Rocky / 树莓派上都能开箱即用，后端需补齐以下通用能力：

1. **服务自动发现兜底**：若用户未配置 `services.json`（或文件不存在），自动发现本机活跃的 `systemd`（user/system）服务与 `docker ps` 容器，新用户装上立刻可见。
2. **内置通用基础自检**：若用户未配置外部 `selftestBin`，自动执行内置检查（根分区水位 < 85%、内存水位 < 90%、SSH/Docker 存活），同时完整兼容外挂自定义 `selftest --json`。
3. **可选模块优雅降级**：WireGuard、自定义 `selftest`、代理等可选模块未安装时一律返回 `200` + `available: false`（与 `reason`），前端平滑降级显示引导，绝不 5xx 报错。
4. **受控运维动作白名单**：仅开放 `GET /api/services/{id}/logs?lines=50`（最近日志）与 `POST /api/services/{id}/restart`（仅白名单内服务，禁止重启 `sshd`/`wireguard` 等锁死通道的关键服务），**严禁任意命令执行接口**。
5. **单二进制静态分发**：Go `CGO_ENABLED=0` 交叉编译产出 `linux/amd64` 与 `linux/arm64`，零 Python/Node 运行时依赖。

---

## 7. Windows 侧完整方案（开发 / 原生封装 / 编译打包）

### 7.1 开发与预览分工（Linux 写代码，Windows 看效果）
- **日常 UI 与接口开发**：在 Linux 改 `desktop/` 代码并 `npm run build`，通过本机 Nginx 反代（同源 `/api`）在 Windows 浏览器实时预览，**无需每次编 `.exe`**。
- **调试 Windows 原生能力**：在 Windows 本机拉取仓库后运行 `cd desktop && npm run tauri dev`，直接弹出原生 Win11 窗口调试（**不在 Linux 上折腾 Tauri 的 Windows 交叉编译**）。

### 7.2 Tauri 2 Windows 原生能力清单（`desktop/src-tauri/`）
1. **系统托盘常驻**：右下角托盘图标随工作站健康状态切换（正常/告警/离线）；右键菜单提供「打开主窗口 / 立即自检 / 退出」；点击窗口关闭默认最小化到托盘而非退出。
2. **外部网页原生打开**：接入 `tauri-plugin-opener`，点击 Quick Links 卡片调用 Windows 默认浏览器打开；Web 模式自动回退 `window.open`。
3. **Windows 原生故障通知**：接入 `tauri-plugin-notification`，后台轮询检测到服务宕机或自检失败时弹出系统原生通知。
4. **开机自启与多工作站切换**：接入 `tauri-plugin-autostart`（设置页可开关）；客户端支持保存多台 Linux 工作站配置（`name` / `baseUrl` / `token`）并一键切换。

### 7.3 编译与发版（二选一，均用原生 Windows 编译）
- **方式 A（推荐，正式发版）**：GitHub Actions `.github/workflows/release.yml`：
  - `ubuntu-latest` 编译 `ai-stationd-linux-{amd64,arm64}`；
  - `windows-latest` 使用官方 `tauri-apps/tauri-action` 自动打包 `AI.Station_<version>_x64-setup.exe` / `.msi`（内置 WebView2 引导）并发布到 GitHub Releases。注意两个名字都对：`tauri.conf.json` 的 `productName` 是带空格的 `AI Station`，本地 `target/` 产物叫 `AI Station_...`，GitHub 上传资产时把空格显示成点，用户看到的资产名是 `AI.Station_...`。
- **方式 B（内网快速自测）**：在局域网 Windows 机器拉最新代码直接跑 `cd desktop && npm ci && npm run tauri build`，1 分钟在本地产出 `.exe` 安装包。
