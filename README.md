# AI Station Desktop

Windows 11 原生 AI 工作站控制中心（**Tauri 2 + React + Tailwind + Linux 轻量守护进程 `ai-stationd`**）。

## 核心定位
- **极简高颜值 Windows 原生应用**：安装包 < 10 MB，支持 Win11 Mica 半透明侧边栏、无边框标题栏、系统托盘红绿灯状态、原生通知。
- **一键直达网页启动台（Quick Links）**：把工作站常用 Web 入口（Orca、Magpie、硬件监控、项目预览、云控制台、自定义书签）收拢成可配置卡片，支持分组、一键默认浏览器打开、状态绿点探活与快捷键。
- **实时工作站驾驶舱**：硬件水位（CPU/内存/显存/磁盘）、核心服务探活、WireGuard 在线设备与二维码、代理节点测速切换、`selftest` 一键自检。

## 上手（M1 已落地，M2 纯 Web 可预览）

```bash
# Linux 守护进程
cd daemon && go build -o ai-stationd . && AI_STATION_TOKEN=your-token ./ai-stationd --addr 127.0.0.1:7777

# 桌面端（浏览器先跑通；未连 daemon 自动进入离线 Mock 预览）
cd desktop && npm install && npm run dev      # http://localhost:5173
cd desktop && npm run build                   # tsc + vite build
```

- 打开即播**像素企业标开机动画**：自上而下的噪声扫描把 60×42 像素标「解析」出来，随后对角线扫光提亮，结束后淡出进入驾驶舱（`?noboot` 可跳过；`prefers-reduced-motion` 只显示终态静帧）。
- 视觉令牌对齐木白官网深色版：墨黑底 `#0d0f11`、银灰强调 `#a9bcc3`、青绿信号色 `#7fcbb9`、零圆角、1px 线、mono 元数据（详见 `docs/ARCHITECTURE.md` 第 4.1 节）。
- 快捷启动台支持分组卡片、`Ctrl+1..9` 直达、增删改与拖拽排序；离线时改动存本机，连上 daemon 后原子写回。
- **地址口径**：前端默认按**同源 `/api`** 请求（不写死任何 `host:port`）——本机 dev 由 vite 代理（`AI_STATION_API` 可覆盖目标），部署由 nginx 反代；Tauri 外壳/跨机直连时才在设置里填完整地址。默认快捷链接直接读仓库里的 `config/links.example.json`，前端不另抄一份。

## 给实现模型（DeepSeek 等）的入口
动手前按顺序读：
1. [`AGENTS.md`](AGENTS.md) — 施工红线与验证要求
2. [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — 完整架构、UI 视觉规范与 M1–M4 分步施工清单
3. [`docs/API-CONTRACT.md`](docs/API-CONTRACT.md) — `daemon/` 与 `desktop/` 的唯一接口契约
4. [`config/links.example.json`](config/links.example.json) — 网页快捷启动器配置样例
