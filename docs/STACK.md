# 参考技术栈：把一台机器搭成 AI 工作站

> 本文是**观测口径**（该有哪些服务）。真正把它们装出来的是装配配方：见 [`STACK-CONTRACT.md`](STACK-CONTRACT.md) 与 `recipes/`（`ai-stationd stack plan`）。
>
> 这是一份**精选搭配**，不是唯一答案。全部选开源/可替换组件，单机可跑，不绑定任何托管服务。
> 与作者本机那套（自研网关 / 自研知识库）刻意不同——这里只选**任何人都能在 30 分钟内装好**的东西。

## 1. 选型原则

1. **一层一责**：网关就是网关，推理就是推理，向量库就是向量库，不选"全家桶"。
2. **可替换**：每层都能换成你熟悉的等价物（下表给了替代项），控制面只探活、不绑死实现。
3. **单机可跑**：默认面向一台 8–16 GB 的常开机器；上 GPU 只是替换推理层。
4. **不引入第二层代理**：不做"网关的网关"。
5. **能被本产品观测**：每个组件都落成 systemd unit 或 docker 容器，`ai-stationd` 用 `systemctl is-active` / `docker inspect` + TCP 探测即可判断状态。

> 先按 [`SCENARIOS.md`](SCENARIOS.md) 判断自己属于哪种情况（单机 / 常开站 / 有 GPU / 团队），再回来选清单。

## 2. 四个档位（直接可用的清单文件）

| 档位 | 文件 | 适合 | 内存 | 服务数 |
|---|---|---|---|---|
| **minimal** | `config/stacks/stack-minimal.json` | 先把控制面跑通，之后再长 | < 1 GB | 3 |
| **agent** | `config/stacks/stack-agent.json` | 个人开发者，本地模型 + 检索 + 聊天 | 8–16 GB | 6 |
| **orca** | `config/stacks/stack-orca.json` | **以 Orca 为工作台**的常开站（推荐个人/小团队） | 16 GB+ | 7 |
| **team** | `config/stacks/stack-team.json` | 3–15 人团队，按人计量、私网回连、备份 | 32 GB+ | 9 |

用法：把 `config.json` 的 `servicesPath` 指向其中一份即可，未安装的条目会显示为未运行（按需删行）。

```bash
# ~/.config/ai-station/config.json
{ "servicesPath": "/etc/ai-station/stacks/stack-agent.json" }
```

## 2.1 当前最新版本（2026-12-06 核对，部署前请再确认一次）

| 组件 | 最新 tag | 来源 |
|---|---|---|
| Orca | `v1.4.291` | GitHub `stablyai/orca` releases |
| LiteLLM | `v1.112.2` | GitHub `berriai/litellm` releases |
| Ollama | `v0.40.21` | GitHub `ollama/ollama` releases |
| Qdrant | `v1.20.3` | GitHub `qdrant/qdrant` releases |
| Open WebUI | `v0.13.5` | GitHub `open-webui/open-webui` releases |
| wg-easy | `v15.5.0` | GitHub `wg-easy/wg-easy` releases |
| Caddy | `v2.11.9` | GitHub `caddyserver/caddy` tags |
| restic | `v0.20.0` | GitHub `restic/restic` releases |
| vLLM | `v0.34.0` | GitHub `vllm-project/vllm` releases |

> 这些版本号只用于"现在装的是哪一档"的判断，不写进任何配置：本仓库**不锁第三方版本**，
> 升级由你按各项目官方说明来做。参考安装命令里也刻意没钉版本，避免半年后照抄失败。

## 3. 各层选型与理由

### 3.1 反向代理 / HTTPS — **Caddy**
- 理由：DNS-01 插件直接签泛域名，不必开放 80/443 到公网；配置就几行。
- 替代：nginx + acme.sh（更熟悉 nginx 就换，本产品只要求"把 `/api` 转给 daemon"）。
- 足迹：~40 MB 常驻。

### 3.2 模型网关 — **LiteLLM Proxy**
- 理由：OpenAI 兼容协议是事实标准（换客户端零改动）；一份配置路由多家上游 + 本地模型；按 key 限额、记账。
- 替代：One-API / New-API（中文界面更顺，但功能与 LiteLLM 高度重叠，二选一即可）。
- 足迹：~200–400 MB（Python）。
- 关键点：**客户端只认一个地址** `http://<station>:4000/v1`，模型名由网关映射，终端工具不用改。

### 3.3 本地推理 — **Ollama**（CPU/小模型）+ 可选 **vLLM**（GPU 吞吐）
- 理由：Ollama 一条命令起服务，模型拉取/量化/显存管理都替你做；顺带提供 `nomic-embed-text` 做向量，省掉单独的 embedding 服务。
- 替代：llama.cpp server（更省内存、参数更细）；有 A100/4090 且要并发时上 vLLM。
- 足迹：基础 ~200 MB 常驻，模型按需（7B q4 ≈ 4–5 GB）。

### 3.4 向量库 — **Qdrant**
- 理由：单二进制/单容器、自带 Web UI（:6333/dashboard）、过滤条件好用；比 pgvector 少一次装数据库的决定。
- 替代：pgvector（已有 Postgres 就用它）、LanceDB（纯本地文件）。
- 足迹：~100 MB 起。

### 3.5 聊天前端 — **Open WebUI**
- 理由：开箱多用户、能同时接 Ollama 与 OpenAI 兼容端点（即 LiteLLM）、支持文档上传做 RAG。
- 替代：LibreChat（更偏多模型对比）、AnythingLLM（更偏"工作区/知识库"）。
- 足迹：~500 MB。

### 3.6 私有网络 — **wg-easy**
- 理由：WireGuard 的 Web 管理面板，扫码即连；路由器只转发 1 个 UDP 端口。
- 替代：原生 `wg-quick` + 手写配置（更可控，但没有二维码界面）。
- 足迹：~30 MB。

### 3.7 备份 — **restic + rclone**
- 理由：加密增量、可校验、可恢复演练；本仓库的 `scripts/restic-offsite` 就是这套的模板。
- 足迹：按数据量。

### 3.8 控制面 — **ai-stationd**（本仓库）
- 只做只读观测 + 白名单运维（日志/重启），不部署上面任何组件。

## 4. 刻意不选的（以及理由）

| 不选 | 理由 |
|---|---|
| AnythingLLM / RAGFlow / Dify 全家桶 | 一个容器吃掉 2–8 GB，且把"检索 + 前端 + 编排"绑在一起，换任何一层都要整体迁 |
| 再加一层 MCP 聚合代理 | LiteLLM 已经统一了模型入口；再多一层只增加故障点 |
| One-API + LiteLLM 同时上 | 功能重叠，两个都要维护 key 与配额，纯属自找麻烦 |
| CPU 上 vLLM | 没有意义；CPU 场景用 Ollama/llama.cpp |
| 公网直连 + 端口映射 | 只留 1 个 UDP（WireGuard）+ 反代，其余一律不暴露 |
| Redis / Postgres 作为"标配" | 单机个人场景不需要；需要时再按需加，控制面不预设 |

## 5. 参考安装命令（版本与参数以各项目官方文档为准）

```bash
# 3.1 Caddy（用发行版包，DNS-01 插件按官方文档编译或装 xcaddy 版）
sudo apt install -y caddy

# 3.2 LiteLLM
docker run -d --name litellm --restart unless-stopped -p 127.0.0.1:4000:4000 \
  -v /etc/litellm:/app/config.yaml -e LITELLM_MASTER_KEY=sk-change-me \
  ghcr.io/berriai/litellm:main-latest --config /app/config.yaml

# 3.3 Ollama
curl -fsSL https://ollama.com/install.sh | sh
ollama pull qwen2.5-coder:7b && ollama pull nomic-embed-text

# 3.4 Qdrant
docker run -d --name qdrant --restart unless-stopped -p 127.0.0.1:6333:6333 \
  -v /var/lib/qdrant:/qdrant/storage qdrant/qdrant

# 3.5 Open WebUI（指向本地 LiteLLM）
docker run -d --name open-webui --restart unless-stopped -p 127.0.0.1:3000:8080 \
  -e OPENAI_API_BASE_URL=http://host.docker.internal:4000/v1 \
  -e OPENAI_API_KEY=sk-change-me -v /var/lib/open-webui:/app/backend/data \
  ghcr.io/open-webui/open-webui:main

# 3.6 wg-easy（UDP 51820 需要放行；面板 51821 走反代或内网）
docker run -d --name wg-easy --restart unless-stopped \
  -e WG_HOST=<你的公网或域名> -e PASSWORD=<面板密码> \
  -p 51820:51820/udp -p 127.0.0.1:51821:51821 \
  -v /etc/wireguard:/etc/wireguard --cap-add NET_ADMIN --cap-add SYS_MODULE \
  ghcr.io/wg-easy/wg-easy
```

> 所有 `-p 127.0.0.1:` 都是刻意的：**只给本机反代用，不直接对公网开口**。
> 对外只有两样东西：反代（443，走域名）与 WireGuard（1 个 UDP 端口）。

## 6. 装完怎么用

1. 把 `servicesPath` 指向选好的清单 → 桌面端「驾驶舱」立刻有服务矩阵。
2. `selftestBin` 留空也能跑内置四项（磁盘 / 内存 / SSH / 容器运行时）。
3. 客户端只配一个地址：`https://<你的域名>/v1`（LiteLLM）或 `http://<station>:11434`（Ollama 直连，不建议跨机）。
4. 想要"按人计量"：在 LiteLLM 里给每人建 key，配额与花费在网关侧统计——本产品只显示它活着没。

## 7. 资源脚印（agent 档实测口径估算）

| 组件 | 常驻内存 | 磁盘 |
|---|---|---|
| ai-stationd | ~25 MB | 7 MB |
| Caddy | ~40 MB | 15 MB |
| LiteLLM | 200–400 MB | ~1 GB（含 Python 依赖） |
| Ollama | ~200 MB（不含模型） | 7B q4 ≈ 4.5 GB |
| Qdrant | ~100–300 MB | 按数据 |
| Open WebUI | ~500 MB | ~1 GB |
| **合计** | **< 2 GB**（不含模型推理峰值） | **~8 GB** |
