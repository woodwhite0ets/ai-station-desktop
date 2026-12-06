# 场景选型：几台机器 / 什么配置 / 要不要本地模型

> 先定约束，再定组件。**永远先回答四个问题**，答案会直接排除掉一半方案。

## 1. 四个问题（决策树）

```text
Q1 有没有一台能 7×24 常开的机器？
   ├─ 没有 → 【S1 单机模式】别建站：Orca 桌面跑本机就够了，站是负担
   └─ 有
      Q2 几个人用？
        ├─ 1 人 ──→ Q3 要不要在自己机器上跑模型？
        │            ├─ 不跑（只调云 API） ──→ 【S2 云模型常开站】
        │            ├─ 跑小模型（≤8B，CPU/8G 显存） ──→ 【S2+ 加 Ollama】
        │            └─ 跑主力（12–24G 显存+） ──→ 【S3 本地模型站】
        └─ 2–15 人 ──→ 【S4 团队站】（必须有统一网关 + 按人凭据）
Q4 需要在外面（咖啡馆 / 4G / 异地）用？
   ├─ 要 → 加 WireGuard（只有 1 个 UDP 端口对外）
   └─ 不要 → 局域网 + 反代即可
```

## 2. 六个典型场景

### S0 · 只在自己的工作笔记本上跑（最常见的真实情况）

先承认一件事：**大多数「我想要个 AI 工作站」的人，其实只需要在自己笔记本上跑，不需要站。**

| 项 | 内容 |
|---|---|
| 装什么 | **Orca 桌面**（必需）+ **AI Station 客户端（可选，本机模式）** |
| 本机模式是什么 | 客户端只当**网页启动台**：不连工作站，也不显示任何硬件/服务样例数据（没数据的地方就空着） |
| 为什么需要它 | 把常用入口（本地 dev server、云控制台、公司系统）收进一个启动台，`Ctrl+1..9` 直达 |
| 什么时候才升级到站 | 出现下面任意一条：设备不止一台 / 需要 7×24 跑 agent / 需要团队共享模型 / 需要在外面回连 |
| 实测内存 | AI Station daemon **14 MB**（实测 RSS）；Orca host 多进程合计 **≈1.4 GB**（本机实测，含 orca-ide --serve 276 MB） |
| 别做的事 | 在笔记本上装网关/向量库/Caddy（用不到，还拖慢开机）；把它当 7×24 站（合盖就断） |

> 判断口径不变：**漏一次有没有后果**。笔记本合盖漏一次没后果 → 它不该承担定时任务。

### S1 · 一台笔记本，没有常开机器

| 项 | 内容 |
|---|---|
| 硬件 | 现有笔记本即可（16 GB 内存起步） |
| 装什么 | **只装 Orca 桌面**（+ 可选本机 `ai-stationd` 看硬件/自检） |
| Orca 角色 | 本机就是 host：仓库、会话、provider 登录都在本机 |
| 模型 | 云 API（key 在 Orca 的 provider 设置里） |
| 不这么做 | 在笔记本上折腾 WireGuard / HTTPS / 备份，收益为零还容易坏 |
| 判断标准 | 「这台机器合盖就断」→ 它不是站 |

### S2 · 一台旧台式/迷你机常开，用云模型（最省钱的「以 Orca 为基础」）

| 项 | 内容 |
|---|---|
| 硬件 | 16–32 GB 内存、无独显即可（N100 / i5-8500 这类） |
| 装什么 | `orca-serve` + `ai-stationd` + Caddy（可选）+ restic 定时器 → 清单 `config/stacks/stack-orca.json` |
| Orca 角色 | 常开机上 `orca serve --bind`，客户端（Windows/mac/手机）只当 UI |
| 模型 | 云 API；**key 只放 host**，客户端不落地 |
| 网络 | 局域网直连 6768；外出时 WireGuard；**不要把 6768 直接暴露公网**（官方也这么要求） |
| 客户端凭据 | 每个客户端一枚独立 token，丢了就吊销（Settings → Shared Server Access） |
| 功耗 | ~10–30 W × 24 h ≈ 7–22 度/月（估算，按当地电价折算） |

### S3 · 有 GPU：本地模型为主，云为兜底

| 项 | 内容 |
|---|---|
| 硬件 | 12–24 GB 显存（3060 12G / 4070 / 4090）+ 32–64 GB 内存 |
| 装什么 | S2 基础上加 `vllm`（或 `ollama`）+ `litellm` → 清单 `stack-agent.json`（GPU 重则用 `stack-team.json` 的 vllm 行） |
| Orca 角色 | host 不变；**provider 指向本地网关** `http://127.0.0.1:4000/v1` |
| 路由 | LiteLLM 里做「本地优先、云端兜底」：本地挂了自动落云，客户端无感 |
| 功耗 | 150–400 W；推理时才吃满，空闲可设 `--gpu-memory-utilization` 降占用 |

### S4 · 双机：常开站 + Windows/笔记本瘦客户端

| 项 | 内容 |
|---|---|
| 拓扑 | Linux 站（host）↔ Windows（Orca 桌面 + 本产品客户端） |
| 装什么 | 站上：`stack-orca.json`；客户端：Orca 安装包 + `AI.Station_<version>_x64-setup.exe`（Release 上的点号名；本地产物是带空格的 `AI Station_...`） |
| 配对 | 站上 `orca serve --pairing-address <ip> --mobile-pairing` 出码 → 客户端 `orca-ide environment add --name <名> --pairing-code <码>` |
| 分屏 | 客户端看驾驶舱（服务/硬件/自检）+ 入口；真正的活都在站上跑 |
| 断线语义 | 客户端合盖不影响 host 上的 agent 继续跑；host 必须醒着且在可达网络里 |

### S5 · 团队 3–15 人

| 项 | 内容 |
|---|---|
| 硬件 | 32 GB+（跑本地模型则 64 GB + GPU） |
| 装什么 | `stack-team.json`：LiteLLM（每人一把 key、按人计量）+ 共享 Qdrant + Open WebUI + Caddy + wg-easy + restic |
| Orca 角色 | 两种都行：**每人一份 host**（隔离好，登录各管各的）或**共享 host**（省资源，但 provider 登录共用，需信任） |
| 凭据 | 模型 key 只存在网关；Orca 的 host token 按人发放、离职即吊销 |
| 备份 | 仓库与知识库进 restic，每周恢复演练一次（演练失败等同备份失败） |
| 成本 | 主要来自云 token 与电费；网关按 key 记账才能回答「谁花了多少」 |

### S6 · 只有 iPad / 手机

| 项 | 内容 |
|---|---|
| 现实 | Orca 移动端是**伴侣**（Beta）：界面由 host 渲染，host 必须醒着且可达 |
| 结论 | 移动端不能当站。要么配一台 S2 的常开站，要么用远程桌面回连 |
| 提醒 | iOS/Android 版本更新滞后于 host，host 升级后手机端可能看不到新功能 |

## 3. 硬件 / 功耗量级（估算，不是报价）

| 配置 | 能跑什么 | 常驻功耗 | 月电耗（估算） |
|---|---|---|---|
| N100 迷你机 16 GB | Orca host + 云模型 + 小 embedding | ~10 W | ~7 度 |
| i5-8500 旧台式 32 GB | 同上 + 7B q4（慢，应急用） | ~30 W | ~22 度 |
| 32 GB + 3060 12G | 7–14B q4 本地主力 + 云兜底 | 150–250 W | 110–180 度 |
| 64 GB + 4090 | 32B q4 / 多 agent 并行 | 250–400 W | 180–290 度 |

判断口径：**电费 × 12 个月 是否小于你一年花的云 token 钱**。小于 → 值得上本地卡；大于 → 只做常开站 + 云模型。

## 4. 场景 → 清单文件

| 场景 | 清单 | 服务数 |
|---|---|---|
| S0 / S1 | 不建站（本机 Orca + 客户端本机模式） | 0 |
| S2 | `config/stacks/stack-orca.json` | 7 |
| S3 | `config/stacks/stack-agent.json`（GPU 重则 `stack-team.json`） | 6 / 9 |
| S4 | 站用 `stack-orca.json` | 7 |
| S5 | `config/stacks/stack-team.json` | 9 |
| 只想先看界面 | `config/stacks/stack-minimal.json` | 3 |

```jsonc
// 站上 ~/.config/ai-station/config.json
{ "servicesPath": "/etc/ai-station/stacks/stack-orca.json" }
```

## 5. Orca 的三个硬边界（选型时必须知道）

1. **host 必须醒着且可达**：客户端睡眠不影响 host 上的 agent，但 host 关机 = 全断。
2. **provider 登录在 host**：你在笔记本上登录的 Codex/Claude 不会带到站上；站上要各装 CLI 并各自登录。
3. **移动端是伴侣且 Beta**：界面由 host 渲染，host 不升级，手机就看不到新功能。

## 6. 常见误配（照着做就踩坑）

| 误配 | 后果 | 正解 |
|---|---|---|
| 笔记本当站，合盖当关机 | 会话断、备份漏 | 站必须是常开设备 |
| 把 6768 / 7777 直接映射公网 | 被扫、被爆破 | 只开 1 个 UDP（WireGuard）+ 反代 |
| 团队共用一份 host 且共用 provider key | 无法归因花费，一人泄露全员受损 | 每人一把网关 key + 独立 host token |
| 没 GPU 却上 vLLM | 一跑就 OOM / 慢到不可用 | CPU 用 Ollama 小模型，或干脆云模型 |
| 只做备份不做恢复演练 | 真出事时发现备份是坏的 | 每周 restic-drill，失败即告警 |
| 3 台机器各写一份配置 | 改一台忘两台 | 状态单点：只用站上那份 config |
