# AI Station Desktop

Windows 11 原生 AI 工作站控制中心（**Tauri 2 + React + Tailwind + Linux 轻量守护进程 `ai-stationd`**）。

## 核心定位
- **极简高颜值 Windows 原生应用**：安装包 < 10 MB，支持 Win11 Mica 半透明侧边栏、无边框标题栏、系统托盘红绿灯状态、原生通知。
- **一键直达网页启动台（Quick Links）**：把工作站常用 Web 入口（Orca、Magpie、硬件监控、项目预览、云控制台、自定义书签）收拢成可配置卡片，支持分组、一键默认浏览器打开、状态绿点探活与快捷键。
- **实时工作站驾驶舱**：硬件水位（CPU/内存/显存/磁盘）、核心服务探活、WireGuard 在线设备与二维码、代理节点测速切换、`selftest` 一键自检。

## 给实现模型（DeepSeek 等）的入口
动手前按顺序读：
1. [`AGENTS.md`](AGENTS.md) — 施工红线与验证要求
2. [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — 完整架构、UI 视觉规范与 M1–M4 分步施工清单
3. [`docs/API-CONTRACT.md`](docs/API-CONTRACT.md) — `daemon/` 与 `desktop/` 的唯一接口契约
4. [`config/links.example.json`](config/links.example.json) — 网页快捷启动器配置样例
