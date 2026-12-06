# 装配契约（STACK-CONTRACT）

> 状态：**M5 已落地（只读）**。`plan` / `status` 已经能跑；`apply`（真的装）是 M6，
> 本文件里凡是标 **M6** 的都还没实现，写在这里是为了先把形状定死。

## 0. 这个契约解决什么

AI Station 现在的边界是「只读观测 + 白名单动作」：装完只得到一块仪表盘，
**工作流本身还得用户自己搭**。装配层要补的就是这一段：

```
选档位 → 出计划（plan）→ 如实报现状（status）→ M6：受控执行 → 自动登记进服务清单 → 自检证明能用
```

目标一句话：**让一个陌生人在一台干净的 Linux 上，从「什么都没有」到「Orca 能连、模型能答、
知识库能查」**，中途不需要自己拼 7 个组件的安装命令。

非目标（明确不做）：

- 不做通用配置管理（不当 Ansible / Nix）；一次装好即可，后续升级交给各组件官方渠道。
- 不做容器编排（不引入 k8s / compose 栈）；docker 只用来跑单容器组件。
- 不接管用户已有的服务；配方只看「有没有、活没活」，不改造别人装好的东西。
- 不做任意命令执行——见第 4 节的硬边界。

## 1. 默认档位：`orca`

产品默认档是 `recipes/stacks/orca.json`（`--stack orca`，也是不传参数时的默认）：

| # | 组件 | 角色 | 形态 | 端口 | 一句话 |
| --- | --- | --- | --- | --- | --- |
| 1 | `ai-stationd` | 必需 | system | 7777 | 本控制面：探活、日志、体检、入口 |
| 2 | `orca` | 必需 | user | 6768 | 工作台 host：仓库 / worktree / 终端 / agent 会话 |
| 3 | `ollama` | 建议 | system | 11434 | 本地模型 + embedding |
| 4 | `qdrant` | 建议 | docker | 6333 | 向量库（知识检索的底座） |
| 5 | `litellm` | 可选 | docker | 4000 | 模型网关：客户端只认一个地址 |
| 6 | `caddy` | 可选 | system | 443 | 反代 + 泛域名 HTTPS（跨机访问进阶项） |
| 7 | `restic` | 可选 | system | — | 加密备份：仓库与知识数据最贵 |

`minimal` 档只有 `ai-stationd`（先把仪表盘跑通）。

**用户搭配其他项目**：把配方文件放进自己的目录，用 `--recipes <dir>` 或环境变量
`AI_STATION_RECIPES=<dir>` 追加；同 `id` 覆盖内置，`<dir>/stacks/*.json` 追加档位。
配方是数据不是代码——用户能加组件，但加不出新的执行能力（第 4 节）。

## 2. 数据模型

### 2.1 组件配方 `recipes/<id>.json`

```json
{
  "schemaVersion": 1,
  "id": "qdrant",
  "title": "向量库（Qdrant）",
  "kind": "docker",                 // system | user | docker | binary
  "desc": "文档与会议记录的检索底座",
  "requiresRoot": true,
  "sizeMB": 300,                    // 只算二进制，不含模型权重与数据
  "ports": [6333],
  "dependsOn": [],                  // 先装谁；走拓扑排序，成环直接拒绝
  "detect": { "container": "qdrant", "port": 6333 },
  "install": [ { "installer": "docker-image", "image": "qdrant/qdrant", "container": "qdrant", "ports": ["6333:6333"], "volumes": ["qdrant-storage:/qdrant/storage"], "restart": "unless-stopped" } ],
  "verify": [ { "kind": "tcp", "port": 6333 }, { "kind": "http", "url": "http://127.0.0.1:6333/healthz", "expectStatus": 200 } ],
  "uninstall": { "installer": "docker-image", "container": "qdrant", "volumes": ["qdrant-storage"] }
}
```

`schemaVersion` 不认的版本**直接拒绝**，不猜、不降级解析。

### 2.2 `detect`：怎么判断它已经在本机（至少给一条）

| 字段 | 含义 | 判定 |
| --- | --- | --- |
| `binary` | PATH 里的可执行名 | 找到 = 在位；`versionArgs` 给了就顺手取版本 |
| `unit` + `unitScope` | unit 名；`system`（默认）/ `user` | `systemctl [--user] is-active` = `active` 才算在位 |
| `container` | docker 容器名 | `docker inspect -f {{.State.Running}}` = `true` |
| `port` | 回环端口 | **只作证据，不作「已装」判据**（可能是别的进程） |

本机没有 systemd / docker 时，对应判据**如实说「跳过」**，不假装「未安装」——
这与 `docs/API-CONTRACT.md` §10 的 `skip` 语义一致。

### 2.3 `install` / `uninstall`：installer 枚举（v1 只有五种）

| `installer` | 必填字段 | 说明 |
| --- | --- | --- |
| `package` | `apt` / `dnf` / `pacman` 至少一个 | 走发行版包管理器；缺该发行版的包名就报「本发行版无此包」 |
| `release-binary` | `repo`、`asset`（含 `{arch}`）、`archMap`（必须覆盖 amd64/arm64）、`format`、`extractTo` 或 `link`；可选 `sha256Asset` | 从 GitHub Release 取。**下载必须带超时 / 重试 / `file://` 兜底**（v0.6.3 的口径），不许再出现静默挂住 |
| `docker-image` | `image`、`container`（安装时两者都要；卸载只要 `container`）；可选 `ports` / `volumes` / `restart` | 单容器组件。没有 docker = 前提缺失，**不去替用户装 docker** |
| `paths` | `paths` | 只用于卸载：删这些路径 |
| `manual` | `doc` 或 `why` | 上游没有无人值守方式时如实标「人工」，plan 里单独计数，M6 不执行 |

`format` 只能是 `bin` / `tar.gz` / `tar.zst` / `tar.xz`。`{arch}` 按 `archMap` 映射
（Orca 用 `x64`、Ollama 用 `amd64`、Qdrant 用 `x86_64` —— 各家命名不统一，映射写在配方里）。

### 2.4 `verify`：装配完成的定义

**「命令返回 0」不算完成，验收过了才算。** 判据三种：

- `{"kind":"tcp","port":N}` — 回环端口可连；
- `{"kind":"http","url":"…","expectStatus":200,"bodyContains":"\"ok\":true"}` — 状态码对**且**响应体含指定片段（`bodyContains` 用来挡「404 页 / 静态站 / 别人的服务冒充」）；
- `{"kind":"command","argv":["restic","version"],"expectExit":0}` — 跑一条固定 argv（不走 shell）。

### 2.5 档位 `recipes/stacks/<id>.json`

```json
{ "schemaVersion": 1, "id": "orca", "title": "以 Orca 为工作台（默认档）", "desc": "…",
  "components": [ { "id": "ai-stationd", "role": "required" }, { "id": "orca", "role": "required" }, … ] }
```

`role` 只能是 `required` / `recommended` / `optional`。**顺序即人的意图**：依赖总排在
依赖者之前，同层按档位里的书写顺序；档位没写但被 `dependsOn` 引用的组件会被补进计划，
角色标 `dependency`。

## 3. CLI（M5 已实现，只读）

```sh
ai-stationd stack list                     # 可用档位（--json 的字段与 GET /api/stack 的 availableStacks 同一份：id/title/desc/isDefault，见 docs/API-CONTRACT.md §13）
ai-stationd stack plan  [--stack orca] [--recipes DIR] [--json]
ai-stationd stack status [--stack orca] [--recipes DIR] [--json]
```

- `plan`：打印有序步骤、安装方式、端口、体积、依赖、验收判据、备注；`--json` 给结构化同一份数据。
- `status`：逐组件探测并列出证据（二进制路径 / unit 状态 / 容器状态 / 端口应答 / 版本）。
  退出码：`0` = 必需组件都在位；`1` = 有必需组件缺失或参数/配方错误；`2` = 用法错误。
- 本版**没有 `apply`**：`ai-stationd stack apply` 直接返回用法错误（2），免得有人以为已经能一键装。
- 同一份数据的 HTTP 面（桌面端「装配」页用）：`GET /api/stack` 与 `GET /api/stack/status`，
  形状见 `docs/API-CONTRACT.md` §13；`status` 在 HTTP 面有 10 秒缓存，`plan` 不缓存。
  两个端点都只读，与 CLI 共用 `BuildPlan` / `recipeStatus` / `Verify`，不另算一遍。

## 4. 安全边界（不可协商）

1. **配方里没有任何 shell 字符串**。installer 是枚举，参数是结构化字段。

   **执行能力的边界由「配方来自哪里」决定**（这是上面那句「不能扩出新的执行能力」的准确表述）：

   - **内置 `recipes/`**（`//go:embed` 进二进制，随发版分发，等价于代码）：允许 `verify.kind=command`，跑的是配方里写死的 argv。
   - **用户目录**（`--recipes <dir>` / `AI_STATION_RECIPES`，也能由 HTTP 的 `?recipes=` 指定；只做追加与同 `id` 覆盖）：**只能是数据**，不允许 `verify.kind=command`。命中就整份拒绝并说明是哪份文件的第几条判据（`400`，不静默降级）；执行阶段还有一道闸门，即使绕过加载也不会跑用户定义的 argv，`status` 里那条判据显示为不通过并注明「用户配方不允许 command 判据」。
   - 用户配方同 `id` 覆盖内置时**不继承**内置的来源戳：覆盖成用户配方就失去 command 资格（自己签发执行能力这条路是封死的）。
   - 因此「配方目录」是运维信任边界：谁能让 daemon 读某个目录，谁就决定了它会执行哪些**内置** argv；用户目录本身永远只贡献数据。
2. **执行面（M6）也不走 shell**：`exec.CommandContext(argv...)`，没有 `sh -c`，不拼接。
3. **root 只按需拿**：`requiresRoot` 的组件由一次性提权会话执行（`sudo` 一条固定命令），
   daemon 自身仍按 `packaging/ai-stationd.service` 里的最小 caps 运行，不常驻 root。
4. **凭据不落配方、不落日志**：网关 key、restic 密码这类只进 `config.json`（0600）或独立配置文件，
   plan / status / 审计日志里一律打码。
5. **只动自己装的东西**：`uninstall` 只删配方里写明的路径/容器/包；不猜、不递归删。
6. **幂等 + 可续跑**：每步先 `detect`，在位就跳过并打印「已在位」；失败非零退出，重跑从断点继续。

## 5. 与既有契约的关系

- 装配完成后把组件写进服务清单（`servicesPath` 指向的 JSON，字段见 `docs/API-CONTRACT.md` §9），
  于是总览页 / 服务矩阵 / 日志 / 白名单重启**立刻可用**——装配不是另起一套，是给观测层喂数据。
- 装配的成功判据与 `GET /api/selftest`（§5）同源：例如「知识库真能查到」这类用例，
  从「用户自己配 selftestBin」变成「装完自动带上」。
- 参考清单 `config/stacks/stack-*.json`（观测用）与 `recipes/`（安装用）**是两件事**：
  前者说「该有哪些服务」，后者说「怎么把它装出来」。M6 落地时由 recipe 生成前者。

## 6. 里程碑

| 阶段 | 内容 | 验收 |
| --- | --- | --- |
| **M5（已完成）** | 本文件 + `recipes/` + `stack list/plan/status` | 干净机器上 `plan` 出 7 步、`status` 如实报未安装；`go test ./...` 绿 |
| **M6** | `apply`：受控执行器逐 step 幂等安装、超时重试、日志落 `~/.local/state/ai-station/`、失败非零 | 干净 `ubuntu:24.04` 容器里从零装到 `status` 全 ✓ 且 `verify` 全过 |
| **M7** | 桌面端「装配」页：选档 → plan 预览 → 复制那条 sudo 命令 → 回来刷状态 | 界面能跑完一次真实装配 |

M6 / M7 的具体参数不在本文件里写死：`apply` 的 CLI 形状、日志位置、审计字段，等 M6 提案时再定。
