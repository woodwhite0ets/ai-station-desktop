# AGENTS.md — ai-station-desktop

## 入口与验证
- 状态：`just status`
- 验收：`just check`（随 M1/M2 落地逐步接入 `go test` / `npm run build` / `cargo check`）
- 工具链：`daemon/` 需 Go 1.22+（仓库根 `.mise.toml` 已 pin，可用 `mise install`）；`desktop/` 需 Node 20+

## 给实现 Agent（DeepSeek / Codex / Claude）的硬规矩
1. **先读契约再写代码**：严格按照 `docs/ARCHITECTURE.md` 和 `docs/API-CONTRACT.md` 实现，**不要擅自修改 JSON 字段名、端口或目录结构**。
2. **按里程碑逐个交付**：一次只做 `docs/ARCHITECTURE.md` 里的一个里程碑（M1 → M2 → M3 → M4），做完跑通对应检查并提交，不要一口气乱改。
3. **隐私安全红线**：本仓可对外开源，**严禁**写死任何真实域名、公网 IP、个人路径、API Token 或 WireGuard 私钥；所有连接地址、网页链接、密钥全部通过运行时配置文件读取。
4. **UI 质量红线**：严格遵守 `docs/ARCHITECTURE.md` 第 4 节的暗黑极客视觉规范（Linear / Raycast 质感），禁止堆砌默认浏览器原生丑按钮或刺眼纯白背景。
5. **跨端访问红线**：非本机访问时前端默认走同源 `/api`（绝不硬编码 `127.0.0.1:<port>`）；Web 预览走本机 Nginx 反代（如 `https://station.home.example.com`），禁止假定用户只在本机打开 `127.0.0.1`。
