# 贡献指南

极简版，够用就好。

## 环境

- `daemon/`：Go 1.22+（仓库根 `.mise.toml` 已 pin，`mise install` 即可）
- `desktop/`：Node 20+

## 动手之前

```sh
just check      # 唯一验收标准，= 样例一致性 + 脚本语法 + go vet/test + 前端构建
just status     # 看一眼当前分支和改动
```

`just check` 全绿再开 PR。改了 `config/*.example.json` 记得 `just sync-assets`（内嵌副本必须与仓库样例一致，否则 CI 红）。

## PR 规矩

- **小步**：一个 PR 只做一件事，标题写清做了什么。
- **CI 绿**：`assets` / `daemon` / `desktop` 三条 job 都要通过，不靠重跑碰运气。
- **约定中文**：提交信息用 `<type>(<scope>): <中文说明>`（如 `fix(daemon): doctor 按复审重修`），代码注释也用中文，解释「为什么」而不是复述代码。
- **先读契约**：动接口前读 [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) 与 [`docs/API-CONTRACT.md`](docs/API-CONTRACT.md)，字段名、端口、目录结构不要擅自改。

## 不要提交

- 真实域名、公网 IP、个人绝对路径（文档里用 `example.com`、`10.0.0.10`、`~/.config/...` 这类值）
- API Token、私钥、WireGuard 配置、`config.json` / `links.json` 这类用户运行时配置
- 构建产物与依赖目录（`.gitignore` 已覆盖 `dist-bin/`、`node_modules/`、`target/`）

误提交了密钥：先在 PR 里说明并换掉那把密钥，再改代码 —— 撤 commit 不等于收回。

## 安全

发现安全问题请走私密渠道，见 [`SECURITY.md`](SECURITY.md)；不要开公开 issue。
