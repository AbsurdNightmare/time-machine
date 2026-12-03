# Time Machine 开放平台改造方案

> 从「演示 Demo」到「可被第三方 Agent 接入的轨迹可视化与定点重试平台」
>
> 基线：2026-12-03 当前仓库（`backend/` Go + `frontend/` Next.js 16 + React Flow 11）
> 读者：你自己（全栈开发），以及未来要接入的 Agent 开发者
> 形式：分阶段实施手册。每一步都给出文件路径、可直接粘贴的代码、改动解释和验收命令。

**怎么读这份文档：**

- 只想知道方向和取舍：读第 0~4 章。
- 准备动手：按第 5 章的 Step 0 → Step 9 顺序做，每步都有验收命令。
- 想先看接入方体验：读 4.8 和 7.6。
- 已经在跑、遇到问题：直接看附录 A 的 FAQ。

**结构：**

| 部分 | 内容 |
| --- | --- |
| 0~1 | 结论、现状盘点、改造映射 |
| 2~3 | 目标形态、总体架构、技术选型 |
| 4 | 对外协议：Run/Event/Checkpoint、接口、fork 语义、错误码 |
| 5 | 分步实施：Step 0 准备 → Step 9 验收 |
| 附录 | FAQ、后续路线、diff 速查、一天版路线 |

---

## 0. 一页纸结论

### 0.1 要做成什么

把现在这个"后端自己编 5 条假事件、前端画出来"的 demo，改造成下面这条真实链路：

1. 任何人的 Agent 项目（Python / TS / Go，LangGraph / 自研 / 其他框架）通过一组 HTTP 接口，把一次任务运行的事件实时上报给平台；
2. 平台把事件持久化，并通过 SSE 实时推给网页；
3. 网页上画出这次运行的流程图，可以暂停、回放、点开任意节点看内容；
4. 在任意节点上修改内容并"从此刻分叉重跑"：平台创建一个子运行，把修改和该节点的 checkpoint 回调给 Agent，Agent 从那里继续执行，新的轨迹实时出现在网页上；
5. 子运行和父运行并排可查，形成"时间机器"式的分支对比。

### 0.2 三个核心决策（先定方向，后面都围绕它）

| 决策 | 选择 | 原因 |
| --- | --- | --- |
| Agent 怎么接入 | **Agent 主动 push 事件**，平台不托管 Agent | 第三方 Agent 的执行环境、依赖、密钥都在对方手里，平台接管执行不现实；push 是侵入性最小的方式 |
| 怎么实现"定点重试" | **回调式 fork**：平台保存 checkpoint，fork 时 POST 到 Agent 的 `resume_url` | 平台不可能知道 Agent 的内部状态和工具副作用；只有 Agent 自己知道怎么从第 N 步恢复。平台负责"记录 + 调度 + 展示" |
| 实时怎么传 | **HTTP POST 写入 + SSE 读出** | 单向推送足够；SSE 比 WebSocket 简单，穿代理友好，前端用 `fetch` 就能消费；不需要双向通道 |

一句话：**平台是 Agent 的"行车记录仪 + 分支调度器"，不是 Agent 的运行时。**

### 0.3 MVP 边界

做：

- 单租户、单 API Key（足够自己用和早期接入）
- SQLite 持久化（零运维，后续可换 Postgres）
- REST 上报 + SSE 实时 + 回调式 fork
- Python SDK + 一个可运行的参考 Agent
- Next.js 网页：运行列表、实时流程图、时间轴、节点详情、fork

暂时不做（放到第 8 步之后）：

- 多租户、项目隔离、用户登录、计费
- 平台托管执行 Agent / 平台直接调用工具
- 分布式消息队列、水平扩展
- LangGraph 等框架的自动适配器（先做通用 SDK）

### 0.4 里程碑

| 里程碑 | 内容 | 预计 |
| --- | --- | --- |
| M1 可接入 | 外部 Agent 能创建 run、上报事件，网页能实时看到 | 2~3 天 |
| M2 可重试 | checkpoint + fork 回调链路打通，参考 Agent 能真正从第 N 步续跑 | +2~3 天 |
| M3 可交付 | 运行列表、分支对比、SDK、鉴权/限流/留存、部署文档 | +3~5 天 |

---

## 1. 现状盘点

### 1.1 现在有什么

| 能力 | 现在的实现 | 文件 | 评价 |
| --- | --- | --- | --- |
| 运行接口 | `POST /api/run`，固定 5 条假事件，SSE 每 500ms 推一条 | `backend/main.go` `handleRun` | 流式链路是通的，但事件是编的 |
| 历史查询 | `GET /api/history?run_id=`，读内存 map | `backend/main.go` `handleHistory` | 有存储概念，但进程重启即丢 |
| 分叉接口 | `POST /api/fork`，固定 4 条假分支事件 | `backend/main.go` `handleFork` | 交互原型在，语义是假的 |
| 流程图 | React Flow，按 `step_id` 排 x 轴，按事件类型分 y 轴 | `frontend/app/page.tsx` | 布局/配色/节点点击都可复用 |
| 时间轴 | range slider 控制可见事件数 | 同上 | 可复用，改成按 `seq` |
| 节点编辑 | 点击节点 → 文本框 → "从此刻分叉重跑" | 同上 | 交互直接复用 |
| 实时消费 | 手写 SSE 解析 `processStream` | 同上 | 抽到 `lib/api.ts` 即可复用 |

### 1.2 核心问题

1. **事件来源是硬编码的。** 平台没有"接收外部事件"的入口，所以别人的 Agent 接不进来。
2. **没有持久化。** `traceStore` 是内存 map，重启丢数据，也不能做真正的 run 列表。
3. **fork 是假的。** 现在只是生成几条"人工介入"的假事件，没有 checkpoint，也没有回调 Agent。
4. **没有契约。** 事件结构只服务于当前前端，没有字段文档、错误码、版本、鉴权、限流。
5. **前端把协议写死在页面里。** SSE 解析、URL、事件类型判断都耦合在 `page.tsx`，无法复用。
6. **节点 ID 用时间戳拼，脆弱。** `node-${timestamp}-${node_name}` 在并发/同毫秒事件下会冲突。
7. **CORS 全开、无鉴权。** 现在只是本地 demo，开放出去前必须收紧。

### 1.3 改造映射：旧代码去哪

| 旧的东西 | 新位置 / 新做法 |
| --- | --- |
| `TraceEvent`（`backend/main.go`） | `internal/model.Event`：增加 `run_id`、`seq`、`parent_seq`、`payload`、`status` |
| `traceStore` map | `internal/store`：SQLite 的 `runs` / `events` / `checkpoints` 三张表 |
| `handleRun` 的假事件 | 保留为 **demo Agent**：`POST /api/v1/demo/runs`，后台协程模拟上报；真实事件走 `POST /api/v1/runs/{id}/events` |
| `handleHistory` | `GET /api/v1/runs/{id}/events`（历史）+ `GET /api/v1/runs/{id}/stream`（实时） |
| `handleFork` 的假分支 | `POST /api/v1/runs/{id}/fork`：复制前缀 + 读 checkpoint + 回调 Agent 的 `resume_url` |
| 前端 `processStream` | `frontend/lib/api.ts` 的 `streamRun` |
| 前端画布 | `frontend/components/TraceGraph.tsx`，x 轴改用 `seq`，支持 `parent_seq` 分支 |
| 前端 `page.tsx` | 拆成 `app/page.tsx`（运行列表）和 `app/runs/[id]/page.tsx`（工作台） |

**不要推倒重来。** 现有的 SSE 消费、React Flow 布局、时间轴、节点编辑面板都能直接迁移；改造的重点是把"事件从哪来"和"fork 怎么真跑"换掉。

---

## 2. 目标形态

### 2.1 三个角色

```
Agent 开发者                 平台                        观众 / 调试者
─────────────               ────                        ────────────
在自己的项目里埋点    →   接收事件、存起来、实时推     →   打开网页看流程图
注册 resume_url       →   保存 checkpoint             →   拖时间轴回放
实现 /resume 回调     ←   fork 时回调 Agent           ←   点节点改内容、重跑
```

### 2.2 一次运行的完整生命周期

1. **创建**：Agent 调用 `POST /api/v1/runs`，带上 `agent_name`、`input`，以及可选的 `resume_url` / `resume_mode`。平台返回 `run_id`。
2. **上报**：Agent 在每一步调用 `POST /api/v1/runs/{run_id}/events`（支持批量），事件里带 `step_id`、`node_name`、`event_type`、`content`。
3. **存档**：在需要支持 fork 的步骤边界，Agent 调用 `POST /api/v1/runs/{run_id}/checkpoint`，把"执行该步之前"的可序列化状态存下来。
4. **结束**：Agent 发一条 `event_type = "finish"` 的事件，或调用 `POST /api/v1/runs/{run_id}/finish`。平台把 run 标为 `completed` / `failed`。
5. **观看**：网页通过 `GET /api/v1/runs/{id}/stream` 消费 SSE，实时画图；打开历史 run 时先补齐历史再等新事件。
6. **分叉**：用户选中第 S 步，修改内容，点"从此刻分叉重跑"。平台：
   - 创建子 run，复制父 run 中 `step_id < S` 的历史事件；
   - 读取父 run 在 S 步的 checkpoint；
   - 回调 Agent 的 `resume_url`，带上子 `run_id`、`from_step`、`override`、`checkpoint`；
   - Agent 恢复状态、应用修改、继续执行，把新事件上报到子 run。
7. **对比**：子 run 的网页显示"父运行第 S 步原内容"和"本次干预"，新轨迹实时长出来。

### 2.3 非目标（明确不做，避免方案膨胀）

- **不做 Agent 运行时托管。** 平台不执行模型调用、不执行工具、不管理 API Key。
- **不做"平台替 Agent 改参数再执行"。** 工具副作用和鉴权在 Agent 侧，平台只传干预指令。
- **MVP 不做多租户。** 先单 API Key；多租户在第 8 步给出演进路径。
- **不追求一次到位的高可用。** SQLite + 单进程足够早期；接口和存储层设计成可替换。

---

## 3. 总体架构

### 3.1 组件图

```
                         ┌──────────────────────────────────┐
                         │  Agent（任意语言 / 框架）          │
                         │  LangGraph / 自研 / Python SDK    │
                         └───────┬──────────────────▲───────┘
              ① POST /runs        │                  │ ④ POST resume_url
              ② POST /events      │                  │   （fork 回调）
              ③ POST /checkpoint  ▼                  │
┌─────────────────────────────────────────────────────────────────┐
│                     Time Machine Backend (Go)                   │
│                                                                 │
│  ┌──────────────┐    ┌────────────────┐    ┌─────────────────┐  │
│  │  Ingest API  │───▶│     Store      │◀───│ Fork Controller │  │
│  │  /api/v1/... │    │    SQLite      │    │  callback +     │  │
│  └──────┬───────┘    └───────┬────────┘    │  mark failed    │  │
│         │ publish            │ read         └─────────────────┘  │
│  ┌──────▼───────┐    ┌───────▼────────┐                         │
│  │   SSE Hub    │───▶│   Stream API   │                         │
│  └──────────────┘    └───────┬────────┘                         │
└──────────────────────────────┼──────────────────────────────────┘
                               │ SSE (text/event-stream)
                    ┌──────────▼───────────┐
                    │   Next.js Web UI     │
                    │   React Flow 画布     │
                    └──────────────────────┘
```

### 3.2 组件职责

| 组件 | 职责 | 不做什么 |
| --- | --- | --- |
| Ingest API | 鉴权、校验、把事件写入 Store、发布到 Hub | 不解释 Agent 逻辑 |
| Store | Run / Event / Checkpoint 的持久化与查询；fork 时复制前缀 | 不做业务判断 |
| SSE Hub | 内存发布订阅，把新事件广播给当前正在看这个 run 的浏览器 | 不做持久化 |
| Stream API | 先补历史、再订阅实时；断线重连用 `after_seq` 去重；心跳保活 | 不推送控制指令 |
| Fork Controller | 创建子 run、读 checkpoint、POST 回调、失败落错误事件 | 不执行 Agent 步骤 |
| Web UI | 运行列表、实时图、时间轴、节点详情、fork 操作 | 不直接持有写权限的 API Key |

### 3.3 为什么是 push + callback（决策记录）

**问题：平台能不能自己实现"从第 3 步重跑"？**

不能。第 3 步之前 Agent 可能已经：

- 调用了外部工具（发邮件、改数据库、下单）；
- 持有了模型上下文（messages、tool_calls、memory）；
- 持有了只有它自己知道的资源句柄（session、临时文件、浏览器页面）。

平台看不到这些，也无法安全地重放。因此：

- **记录**由 Agent 上报（push）；
- **恢复**由 Agent 实现（callback）；
- **平台**只负责"把第 S 步的状态和修改交给 Agent"，并在网页上把新轨迹画出来。

这带来一个必须提前说清楚的接入要求：**Agent 必须是一个长期在线的 HTTP 服务**（不能是一次性脚本）。如果 Agent 是 serverless / 批处理，就需要一个队列或常驻 worker 来接 `resume` 回调。参考 Agent 会在第 7 步演示。

### 3.4 技术选型

| 层 | 选择 | 理由 | 后续可换 |
| --- | --- | --- | --- |
| HTTP | Go 标准库 `net/http` + Go 1.22 路由模式 | 无框架依赖，当前就是标准库 | chi / gin |
| 存储 | SQLite（`modernc.org/sqlite`，纯 Go 无 CGO） | Windows 直接能跑，零运维 | Postgres（Store 接口不变） |
| 实时 | SSE | 单向、简单、穿代理、`fetch` 可读 | WebSocket |
| 前端 | Next.js App Router + React Flow 11 | 当前技术栈 | — |
| 序列化 | JSON | 通用 | Protobuf（高频场景） |

> 关于 OpenTelemetry：事件模型可以参考 OTel GenAI 语义约定（`gen_ai.*`），但 MVP 不引入 OTel SDK。等协议稳定后，在 SDK 里加一层 OTel exporter，或提供 `POST /api/v1/otel/v1/traces` 的转换入口即可。

---

## 4. 开放协议设计

这一节是"对外契约"。第三方的 Agent 只依赖这一节，不依赖你的内部代码。

### 4.1 Run（一次运行）

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | string | 平台生成 | `run_` + 24 位十六进制，不可猜 |
| `parent_run_id` | string | 否 | fork 出来的子 run 指向父 run |
| `fork_from_step` | int | 否 | 从父 run 的第几步分叉 |
| `agent_name` | string | 是 | 例如 `customer-support-agent` |
| `title` | string | 否 | 展示标题，默认等于 `agent_name` |
| `input` | string | 否 | 本次任务的原始输入 |
| `status` | enum | 平台维护 | `running` / `completed` / `failed` / `canceled` |
| `metadata` | object | 否 | 自由字段：模型名、版本、环境、trace_id 等；不要放密钥 |
| `override` | string | 平台写入 | fork 时用户输入的干预指令 |
| `resume_mode` | enum | 否 | `none` / `replay` / `resume`，见 4.6 |
| `created_at` | int64 | 平台 | Unix 毫秒 |
| `finished_at` | int64 | 否 | Unix 毫秒 |

`resume_url` 只存服务端，**绝不出现在任何读接口的 JSON 里**（Go 里用 `json:"-"`）。

### 4.2 Event（事件）

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | int64 | 平台生成 | 全局自增，仅用于数据库 |
| `run_id` | string | 平台 | 所属运行 |
| `seq` | int64 | 平台生成 | 运行内严格递增，从 1 开始；排序、游标、画布 x 轴都用它 |
| `step_id` | int | 是* | 逻辑步骤号；不传则平台用 `seq` 填充。同一 `step_id` 可以有多条事件（如 action + observation） |
| `parent_seq` | int64 | 否 | 图上的父事件；不传则默认链到上一条。用来表达并行/树状轨迹 |
| `node_name` | string | 是 | 节点名，例如 `LLM`、`Tool:search`、`Output` |
| `event_type` | string | 是 | 见 4.5；也允许自定义 |
| `content` | string | 否 | 人类可读内容，前端直接展示（≤ 64KB） |
| `payload` | object | 否 | 结构化数据：工具入参/出参、token 用量、错误栈等（≤ 256KB） |
| `status` | enum | 否 | `ok` / `error`，默认 `ok` |
| `timestamp` | int64 | 否 | Unix 毫秒，不传则平台补当前时间 |

\* `step_id` 在协议上可省略，但**要支持 fork 就必须认真设计它**：它决定 checkpoint 的键，也决定用户能点哪一步重跑。

### 4.3 Checkpoint（可恢复状态）

- 调用：`POST /api/v1/runs/{id}/checkpoint`，body 为 `{ "step_id": 3, "state": { ... } }`
- 语义：**执行 step_id 这一步之前**的状态快照。
- 内容由 Agent 决定，建议至少包含：`messages`、`plan`、待调用的工具名与参数、外部资源 ID、memory、循环计数。
- 平台原样存储、原样回传给 `resume_url`，不解释内容。
- 单条 ≤ 256KB。不要放密钥、token、用户隐私原文。
- 同一个 `(run_id, step_id)` 重复上报会覆盖（upsert）。

### 4.4 接口清单

| 方法 | 路径 | 鉴权 | 用途 |
| --- | --- | --- | --- |
| `POST` | `/api/v1/runs` | API Key | 创建运行 |
| `GET` | `/api/v1/runs` | 公开* | 运行列表 |
| `GET` | `/api/v1/runs/{id}` | 公开* | 运行详情 |
| `POST` | `/api/v1/runs/{id}/events` | API Key | 批量上报事件（1~100 条） |
| `GET` | `/api/v1/runs/{id}/events?after_seq=` | 公开* | 拉历史事件 |
| `GET` | `/api/v1/runs/{id}/stream?after_seq=` | 公开* | SSE 实时流 |
| `POST` | `/api/v1/runs/{id}/checkpoint` | API Key | 保存 checkpoint |
| `POST` | `/api/v1/runs/{id}/finish` | API Key | 显式结束运行 |
| `POST` | `/api/v1/runs/{id}/fork` | API Key | 从某步分叉 |
| `POST` | `/api/v1/demo/runs` | 公开（仅开发） | 内置示例运行 |

\* MVP 的读接口公开，靠不可猜的 `run_id` 做能力 URL。多租户上线时必须加读鉴权（见 8.6）。浏览器里的写操作（fork）通过 Next.js 的 BFF 路由注入 Key，**不把 Key 放进 `NEXT_PUBLIC_*`**。

### 4.5 事件语义与图布局

| `event_type` | 含义 | 画布泳道 | 备注 |
| --- | --- | --- | --- |
| `start` | 入口 / 人工干预 | y=0 | fork 时 Agent 可以用它标出干预点 |
| `thought` | 模型思考、计划、决策 | y=150 | |
| `action` | 工具调用、外部动作 | y=300 | |
| `observation` | 工具返回、环境反馈 | y=450 | 通常 `parent_seq` 指向对应的 action |
| `finish` | 最终输出 | y=750 | 平台自动把 run 标为 `completed` |
| `error` | 错误 | y=600 | 不自动结束，Agent 可以恢复后继续 |
| 其他 | 自定义业务事件 | y=150 | 前端灰色兜底 |

三条"编号"的分工，务必在 SDK 注释里写清楚：

- `step_id`：**业务步骤**，用于 checkpoint 和 fork 定位。
- `seq`：**服务端顺序**，用于排序、断线续传、画布 x 轴。
- `parent_seq`：**图的边**，用于表达并行/树状；不传就是链式。

### 4.6 Fork / Resume 协议（本方案的核心）

#### 三种模式

| `resume_mode` | 平台行为 | Agent 行为 | 适用 |
| --- | --- | --- | --- |
| `none` | 拒绝 fork，返回 409 `resume_not_supported` | 不需要实现回调 | 只想看轨迹 |
| `replay` | **不复制**历史；创建空子 run；回调 Agent | 从第 1 步用 `override` 重新跑，所有事件上报到子 run | 副作用可重放、或 Agent 没有 checkpoint |
| `resume` | **复制 `step_id < from_step` 的历史**；读取 `from_step` 的 checkpoint；回调 Agent | 从 checkpoint 恢复，从 `from_step` 继续，事件上报到子 run | 推荐；真正"定点重试" |

#### 一次 fork 的时序

```mermaid
sequenceDiagram
    autonumber
    participant U as 用户(Web)
    participant P as Platform
    participant A as Agent Service

    U->>P: POST /api/v1/runs/{parent}/fork<br/>{from_step: 3, override: "改用只读命令"}
    P->>P: 校验 step 存在、resume_mode
    P->>P: 创建 child run
    P->>P: 复制 step_id < 3 的事件
    P->>P: 读取 step 3 的 checkpoint
    P-->>U: 201 {child_run}
    P->>A: POST resume_url<br/>{run_id, parent_run_id, fork_from_step,<br/>override, checkpoint, ingest_url}
    A-->>P: 202 Accepted（尽快返回）
    A->>P: POST /runs/{child}/events {...}
    P-->>U: SSE 实时推 child 事件
    A->>P: POST /runs/{child}/finish
```

#### 平台回调给 Agent 的 payload

```json
{
  "event": "run.forked",
  "run_id": "run_child_xxx",
  "parent_run_id": "run_parent_yyy",
  "fork_from_step": 3,
  "mode": "resume",
  "override": "改用只读命令，不要重启服务",
  "checkpoint_step": 3,
  "checkpoint": {
    "messages": ["..."],
    "plan": "检查 CPU 并给出建议",
    "next_step": 3
  },
  "ingest_url": "https://tm.example.com/api/v1/runs/run_child_xxx/events",
  "stream_url": "https://tm.example.com/api/v1/runs/run_child_xxx/stream"
}
```

注意：

- `checkpoint` 就是 Agent 在 `POST /checkpoint` 时传的 `state` 原样；没有则为 `null` / 省略。
- `checkpoint_step` 表示这个快照实际对应哪一步。Agent 在 S 步没有精确快照时，平台会退回到 `<= S` 的最近一个，Agent 需要据此决定从哪里接。
- 平台**不会**把主 API Key 放进 payload。Agent 用自己的配置里的 Key 上报。
- 回调要求 Agent 在 15 秒内返回 2xx，然后异步续跑。平台不等待续跑完成。
- Agent 必须对 `run_id` 做幂等：同一个子 run 的续跑只能启动一次（平台 MVP 只调一次，但网络重试/人工重放要防）。
- 回调失败（连不上、非 2xx）时，平台把子 run 标为 `failed`，并写入一条 `node_name = "Platform"` 的 `error` 事件，网页上能直接看到原因。

#### 为什么复制 `step_id < from_step`，而不是 `<=`

fork 的语义是"**从第 S 步之前的状态重新执行 S**"。所以：

- 父 run 中 S 步的事件（原 action/observation）不复制；
- 子 run 从 S 步重新开始，Agent 用 override 生成新的 S 步事件；
- 这样网页上子 run 是干净的新分支，父 run 保留原轨迹，二者对比清晰。

#### 一个隐含约束：`step_id` 单调不减

平台复制前缀时按 `seq` 重新编号。如果 `step_id` 乱序（例如事件顺序是 step 1、3、2），按 `step_id < S` 筛出来的前缀可能不是父 run 的前 N 条，`parent_seq` 就会指错。因此协议要求：

> `step_id` 随执行推进单调不减；同一个 `step_id` 内可以有多条事件（action + observation）。

这不会限制正常的 ReAct 循环（1,2,3,4...），只是禁止"回退到更小的 step 号"。

#### 没有 checkpoint 怎么办

平台仍然回调，`checkpoint` 为 `null`。Agent 可以：

1. 用 `parent_run_id` + `from_step` 去自己的存储里找状态；
2. 通过 `stream_url` 拉父 run 的事件自行重建；
3. 退化为从头重放（相当于 `replay`）。

平台不强制，但会在协议文档里写明：**想获得可靠的定点重试，请在可 fork 的步骤上报 checkpoint。**

### 4.7 鉴权、错误与限制

#### 鉴权

- 写接口：`Authorization: Bearer <api_key>`。
- MVP 只有一个 Key，放在后端环境变量 `TM_API_KEY`；Agent 用自己的环境变量持有。接入方找平台方要 Key，通过安全渠道发放，不要写进前端或公开仓库。
- 浏览器写操作走 Next.js BFF（`/app/api/runs/[id]/fork/route.ts`），由服务端注入 Key。
- 读接口公开，靠 `run_id` 不可猜；这是 MVP 的折中，不是最终安全模型。

#### 错误格式

所有错误统一为：

```json
{
  "error": {
    "code": "resume_not_supported",
    "message": "this run's agent did not register a resume_url..."
  }
}
```

| HTTP | `code` | 场景 |
| --- | --- | --- |
| 400 | `invalid_json` | body 不是合法 JSON |
| 400 | `agent_name_required` | 创建 run 缺 agent_name |
| 400 | `invalid_resume_mode` | resume_mode 不在枚举内 |
| 400 | `invalid_resume_url` | 开了 resume 但 URL 不合法 |
| 400 | `invalid_batch` | 事件数为 0 或 >100 |
| 400 | `invalid_event` | 缺 node_name / event_type |
| 400 | `invalid_from_step` | fork 的 from_step ≤ 0 |
| 400 | `step_not_found` | fork 的 step 在该 run 里不存在 |
| 400 | `invalid_status` | finish 的 status 不合法 |
| 401 | `unauthorized` | Key 缺失/错误 |
| 404 | `run_not_found` | run 不存在 |
| 409 | `resume_not_supported` | run 没有 resume_url 或 mode=none |
| 413 | `event_too_large` / `override_too_large` | 超过大小限制 |
| 500 | `store_error` | 存储错误 |

#### 限制

| 项 | 限制 | 原因 |
| --- | --- | --- |
| 单次事件数 | 100 | 防止一次请求打爆 |
| `content` | 64KB | 网页展示 |
| `payload` | 256KB | 结构化数据 |
| checkpoint `state` | 256KB | SQLite 单行不宜过大 |
| `override` | 32KB | 人工输入 |
| 请求体 | 2MB | 总闸 |
| 回调超时 | 15s | 只要求 Agent 接受，不等待完成 |

### 4.8 给 Agent 开发者的接入指南（对外文档的雏形）

**只想可视化（5 分钟）：**

```python
from timemachine import Client

tm = Client("https://tm.example.com", "tm_live_xxx")
run = tm.start_run("my-agent", "查一下服务器为什么变慢")
run.event("LLM", "thought", "先看 CPU 和内存")
run.event("Tool", "action", "get_system_metrics()")
run.event("Tool", "observation", "cpu=99%, mem=61%")
run.event("Output", "finish", "CPU 过高，建议清理缓存")
```

不传 `resume_url` 时 `resume_mode` 自动是 `none`，网页上 fork 按钮禁用。

**想支持定点重试（再加两件事）：**

1. 创建 run 时传 `resume_url`（必须是长期在线的 HTTP 服务）和 `resume_mode="resume"`；
2. 在每个可 fork 的步骤前调用 `run.checkpoint(step_id, state)`，并提供 `POST /resume` 处理平台回调。

参考实现见第 7 步。

---

## 5. 分步实施

> 约定：路径相对仓库根 `D:\agent\time-machine`。
> `[新增]` 新建文件；`[重写]` 用给出的内容整体替换；`[修改]` 按说明改指定行。
> 每一步结束都应该是**可编译、可运行**的，不要攒到最后一起调。

### Step 0 准备（约 0.5 天）

#### 0.1 版本管理

现在根目录不是 git 仓库，只有 `frontend/.git`（且有几个未提交改动）。建议在根目录建一个仓库，把前后端放在一起管理：

```bash
cd D:/agent/time-machine
git init
# 先确认 frontend 这个嵌套仓库没有你需要保留的远程/分支：
#   git -C frontend log --oneline
#   git -C frontend remote -v
# 确认后移除嵌套的 .git（会丢掉它的提交历史，介意就先备份）：
rm -rf frontend/.git
```

根目录 `.gitignore`：

```gitignore
node_modules/
.next/
*.db
*.db-shm
*.db-wal
.env
.env.local
```

提交一个改造前的快照：

```bash
git add .
git commit -m "chore: snapshot before open-platform refactor"
```

#### 0.2 环境变量

`backend/.env.example`（新增，仅作文档；Go 不自动读 .env，运行前 export 或写进启动脚本）：

```bash
TM_ADDR=:8888
TM_DB=time-machine.db
TM_API_KEY=dev-key-change-me
TM_PUBLIC_URL=http://localhost:8888
TM_ALLOW_ORIGINS=http://localhost:3000
TM_DEMO=1
```

`frontend/.env.local`（新增）：

```bash
NEXT_PUBLIC_TM_API=http://localhost:8888
NEXT_PUBLIC_TM_DEMO=1
TM_BACKEND_URL=http://localhost:8888
TM_API_KEY=dev-key-change-me
```

注意：`TM_API_KEY` **不要**加 `NEXT_PUBLIC_` 前缀。只有 `TM_BACKEND_URL` 和 `TM_API_KEY` 会被 Next 的 BFF 路由在服务端读取。

#### 0.3 安装 SQLite 驱动

```bash
cd backend
go get modernc.org/sqlite@latest
go mod tidy
```

`modernc.org/sqlite` 是纯 Go 实现，Windows 上不需要 CGO/GCC，适合当前环境。

#### 0.4 目标目录

```text
backend/
  main.go                          [重写]
  go.mod / go.sum                  [更新]
  internal/
    config/config.go               [新增]
    model/model.go                 [新增]
    store/store.go                 [新增] 存储接口
    store/sqlite.go                [新增] SQLite 实现
    store/store_test.go            [新增] fork 语义测试
    hub/hub.go                     [新增] SSE 发布订阅
    api/server.go                  [新增] 路由/中间件/错误
    api/runs.go                    [新增] 创建/列表/详情
    api/events.go                  [新增] 事件/结束/checkpoint
    api/stream.go                  [新增] SSE 实时流（Step 4）
    api/fork.go                    [新增] fork 回调（Step 5）
    api/demo.go                    [新增] 内置示例 Agent（Step 5）
frontend/
  lib/types.ts                     [新增]
  lib/api.ts                       [新增]
  components/TraceGraph.tsx        [新增]
  components/StatusBadge.tsx       [新增]
  app/page.tsx                     [重写] 运行列表
  app/runs/[id]/page.tsx           [新增] Suspense 外壳
  app/runs/[id]/workspace.tsx      [新增] 工作台客户端组件
  app/api/runs/[id]/fork/route.ts  [新增] BFF，服务端注入 Key
sdks/python/                       [新增] Python SDK
examples/resumable_agent/          [新增] 支持 resume 的参考 Agent
```

---

### Step 1 领域模型与配置（约 0.5 天）

#### 1.1 `[新增] backend/internal/model/model.go`

```go
package model

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

const (
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCanceled  = "canceled"
)

const (
	ResumeNone   = "none"
	ResumeReplay = "replay"
	ResumeResume = "resume"
)

// Run 是一次 Agent 任务的索引。
// ResumeURL 只在服务端使用，任何读接口都不能返回它。
type Run struct {
	ID           string          `json:"id"`
	ParentRunID  string          `json:"parent_run_id,omitempty"`
	ForkFromStep int             `json:"fork_from_step,omitempty"`
	AgentName    string          `json:"agent_name"`
	Title        string          `json:"title"`
	Input        string          `json:"input"`
	Status       string          `json:"status"`
	Metadata     json.RawMessage `json:"metadata,omitempty"`
	Override     string          `json:"override,omitempty"`
	ResumeURL    string          `json:"-"`
	ResumeMode   string          `json:"resume_mode"`
	CreatedAt    int64           `json:"created_at"`
	FinishedAt   *int64          `json:"finished_at,omitempty"`
}

// Event 是一条轨迹事件。
// Seq 由平台分配；StepID 由 Agent 决定（用于 checkpoint/fork）；
// ParentSeq 用来表达并行/树状轨迹，不填则链到上一条。
type Event struct {
	ID        int64           `json:"id"`
	RunID     string          `json:"run_id"`
	Seq       int64           `json:"seq"`
	StepID    int             `json:"step_id"`
	ParentSeq *int64          `json:"parent_seq,omitempty"`
	NodeName  string          `json:"node_name"`
	EventType string          `json:"event_type"`
	Content   string          `json:"content"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Status    string          `json:"status"`
	Timestamp int64           `json:"timestamp"`
}

func NowMS() int64 {
	return time.Now().UnixMilli()
}

// NewRunID 生成 24 位十六进制的不可猜 ID。
func NewRunID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "run_" + hex.EncodeToString(b)
}
```

#### 1.2 `[新增] backend/internal/config/config.go`

```go
package config

import (
	"os"
	"strings"
)

type Config struct {
	Addr          string
	DBPath        string
	APIKey        string
	PublicBaseURL string
	AllowOrigins  []string
	EnableDemo    bool
}

func Load() Config {
	origins := strings.Split(env("TM_ALLOW_ORIGINS", "http://localhost:3000"), ",")
	for i := range origins {
		origins[i] = strings.TrimSpace(origins[i])
	}
	return Config{
		Addr:          env("TM_ADDR", ":8888"),
		DBPath:        env("TM_DB", "time-machine.db"),
		APIKey:        env("TM_API_KEY", "dev-key-change-me"),
		PublicBaseURL: env("TM_PUBLIC_URL", "http://localhost:8888"),
		AllowOrigins:  origins,
		EnableDemo:    env("TM_DEMO", "1") == "1",
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
```

**为什么这么设计：**

- 时间统一用 `int64` Unix 毫秒，SQLite 存 INTEGER，前端 JS 也直接用，避免时区/解析问题。
- `ResumeURL` 用 `json:"-"`，从类型层面杜绝泄漏；读接口返回 `Run` 时不需要手动裁剪。
- `Metadata` / `Payload` 用 `json.RawMessage`，平台不解析 Agent 的业务数据，只负责搬运。
- `ResumeMode` 是 fork 行为的开关，必须有明确枚举，不能让前端猜。

**验收：**

```bash
cd backend
go build ./...
```

此时 `main.go` 还是旧的，不影响新包编译。

---

### Step 2 持久化层（约 1 天）

#### 2.1 `[新增] backend/internal/store/store.go`

```go
package store

import (
	"context"
	"encoding/json"

	"backend/internal/model"
)

type Store interface {
	CreateRun(ctx context.Context, run *model.Run) error
	GetRun(ctx context.Context, id string) (*model.Run, error)
	ListRuns(ctx context.Context, limit int) ([]*model.Run, error)
	SetRunStatus(ctx context.Context, id, status string, finishedAt *int64) error

	AppendEvents(ctx context.Context, runID string, events []model.Event) ([]model.Event, error)
	ListEvents(ctx context.Context, runID string, afterSeq int64) ([]model.Event, error)
	HasStep(ctx context.Context, runID string, stepID int) (bool, error)

	SaveCheckpoint(ctx context.Context, runID string, stepID int, state json.RawMessage) error
	GetCheckpoint(ctx context.Context, runID string, stepID int) (json.RawMessage, error)
	GetLatestCheckpoint(ctx context.Context, runID string, maxStep int) (int, json.RawMessage, error)

	// ForkRun 创建子 run；resume 模式下复制父 run 中 step_id < fromStep 的事件和 checkpoint。
	ForkRun(ctx context.Context, parentID string, fromStep int, child *model.Run) error

	Close() error
}
```

接口先定下来，后面换 Postgres 时只换实现。

#### 2.2 `[新增] backend/internal/store/sqlite.go`

```go
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	_ "modernc.org/sqlite"

	"backend/internal/model"
)

var ErrNotFound = errors.New("not found")

type SQLite struct {
	db *sql.DB
}

type rowScanner interface {
	Scan(dest ...any) error
}

var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS runs (
		id             TEXT PRIMARY KEY,
		parent_run_id  TEXT NOT NULL DEFAULT '',
		fork_from_step INTEGER NOT NULL DEFAULT 0,
		agent_name     TEXT NOT NULL,
		title          TEXT NOT NULL DEFAULT '',
		input          TEXT NOT NULL DEFAULT '',
		status         TEXT NOT NULL DEFAULT 'running',
		metadata       TEXT NOT NULL DEFAULT '{}',
		override       TEXT NOT NULL DEFAULT '',
		resume_url     TEXT NOT NULL DEFAULT '',
		resume_mode    TEXT NOT NULL DEFAULT 'none',
		created_at     INTEGER NOT NULL,
		finished_at    INTEGER
	)`,
	`CREATE TABLE IF NOT EXISTS events (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		run_id      TEXT NOT NULL,
		seq         INTEGER NOT NULL,
		step_id     INTEGER NOT NULL,
		parent_seq  INTEGER,
		node_name   TEXT NOT NULL,
		event_type  TEXT NOT NULL,
		content     TEXT NOT NULL DEFAULT '',
		payload     TEXT NOT NULL DEFAULT '{}',
		status      TEXT NOT NULL DEFAULT 'ok',
		timestamp   INTEGER NOT NULL,
		UNIQUE (run_id, seq),
		FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
	)`,
	`CREATE INDEX IF NOT EXISTS idx_events_run_seq ON events (run_id, seq)`,
	`CREATE TABLE IF NOT EXISTS checkpoints (
		run_id     TEXT NOT NULL,
		step_id    INTEGER NOT NULL,
		state      TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (run_id, step_id),
		FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
	)`,
}

func OpenSQLite(path string) (*SQLite, error) {
	dsn := fmt.Sprintf(
		"file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)",
		filepath.ToSlash(path),
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// 单连接：SQLite 写串行化，MVP 足够，彻底避免 SQLITE_BUSY。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, stmt := range schemaStatements {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	return &SQLite{db: db}, nil
}

func (s *SQLite) Close() error { return s.db.Close() }

func (s *SQLite) CreateRun(ctx context.Context, r *model.Run) error {
	if len(r.Metadata) == 0 {
		r.Metadata = json.RawMessage(`{}`)
	}
	if r.ResumeMode == "" {
		r.ResumeMode = model.ResumeNone
	}
	if r.Status == "" {
		r.Status = model.StatusRunning
	}
	if r.CreatedAt == 0 {
		r.CreatedAt = model.NowMS()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO runs
		(id,parent_run_id,fork_from_step,agent_name,title,input,status,metadata,override,resume_url,resume_mode,created_at,finished_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.ParentRunID, r.ForkFromStep, r.AgentName, r.Title, r.Input,
		r.Status, string(r.Metadata), r.Override, r.ResumeURL, r.ResumeMode,
		r.CreatedAt, nullI64(r.FinishedAt),
	)
	return err
}

func (s *SQLite) GetRun(ctx context.Context, id string) (*model.Run, error) {
	row := s.db.QueryRowContext(ctx, `SELECT
		id,parent_run_id,fork_from_step,agent_name,title,input,status,metadata,override,resume_url,resume_mode,created_at,finished_at
		FROM runs WHERE id=?`, id)
	return scanRun(row)
}

func (s *SQLite) ListRuns(ctx context.Context, limit int) ([]*model.Run, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `SELECT
		id,parent_run_id,fork_from_step,agent_name,title,input,status,metadata,override,resume_url,resume_mode,created_at,finished_at
		FROM runs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]*model.Run, 0, limit)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLite) SetRunStatus(ctx context.Context, id, status string, finishedAt *int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET status=?, finished_at=? WHERE id=?`,
		status, nullI64(finishedAt), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AppendEvents 在一个事务里分配 seq 并写入；返回带 id/seq 的事件。
func (s *SQLite) AppendEvents(ctx context.Context, runID string, in []model.Event) ([]model.Event, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM runs WHERE id=?`, runID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM events WHERE run_id=?`, runID).Scan(&seq); err != nil {
		return nil, err
	}

	out := make([]model.Event, 0, len(in))
	for _, e := range in {
		if e.Timestamp == 0 {
			e.Timestamp = model.NowMS()
		}
		if e.Status == "" {
			e.Status = "ok"
		}
		if len(e.Payload) == 0 {
			e.Payload = json.RawMessage(`{}`)
		}
		seq++
		e.RunID = runID
		e.Seq = seq
		if e.StepID == 0 {
			e.StepID = int(seq)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO events
			(run_id,seq,step_id,parent_seq,node_name,event_type,content,payload,status,timestamp)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			e.RunID, e.Seq, e.StepID, nullI64(e.ParentSeq), e.NodeName,
			e.EventType, e.Content, string(e.Payload), e.Status, e.Timestamp,
		)
		if err != nil {
			return nil, err
		}
		e.ID, err = res.LastInsertId()
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *SQLite) ListEvents(ctx context.Context, runID string, afterSeq int64) ([]model.Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT
		id,run_id,seq,step_id,parent_seq,node_name,event_type,content,payload,status,timestamp
		FROM events WHERE run_id=? AND seq>? ORDER BY seq`, runID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.Event, 0, 16)
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

func (s *SQLite) HasStep(ctx context.Context, runID string, stepID int) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM events WHERE run_id=? AND step_id=? LIMIT 1`, runID, stepID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *SQLite) SaveCheckpoint(ctx context.Context, runID string, stepID int, state json.RawMessage) error {
	if len(state) == 0 {
		return errors.New("empty checkpoint")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO checkpoints (run_id,step_id,state,created_at)
		VALUES (?,?,?,?)
		ON CONFLICT(run_id,step_id) DO UPDATE SET state=excluded.state, created_at=excluded.created_at`,
		runID, stepID, string(state), model.NowMS(),
	)
	return err
}

func (s *SQLite) GetCheckpoint(ctx context.Context, runID string, stepID int) (json.RawMessage, error) {
	var state string
	err := s.db.QueryRowContext(ctx,
		`SELECT state FROM checkpoints WHERE run_id=? AND step_id=?`, runID, stepID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return json.RawMessage(state), nil
}

// GetLatestCheckpoint 返回 <= maxStep 的最近一个 checkpoint。
// fork 时如果精确步骤没有快照，就退回到最近的一个，并在回调 payload 里带上 checkpoint_step。
func (s *SQLite) GetLatestCheckpoint(ctx context.Context, runID string, maxStep int) (int, json.RawMessage, error) {
	var step int
	var state string
	err := s.db.QueryRowContext(ctx,
		`SELECT step_id, state FROM checkpoints
		 WHERE run_id=? AND step_id<=? ORDER BY step_id DESC LIMIT 1`,
		runID, maxStep).Scan(&step, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, ErrNotFound
	}
	if err != nil {
		return 0, nil, err
	}
	return step, json.RawMessage(state), nil
}

func (s *SQLite) ForkRun(ctx context.Context, parentID string, fromStep int, child *model.Run) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM runs WHERE id=?`, parentID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	if len(child.Metadata) == 0 {
		child.Metadata = json.RawMessage(`{}`)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO runs
		(id,parent_run_id,fork_from_step,agent_name,title,input,status,metadata,override,resume_url,resume_mode,created_at,finished_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		child.ID, parentID, fromStep, child.AgentName, child.Title, child.Input,
		model.StatusRunning, string(child.Metadata), child.Override, child.ResumeURL,
		child.ResumeMode, model.NowMS(), nil,
	); err != nil {
		return err
	}

	// replay 模式从头重放，不复制任何历史；resume 模式复制 fork 点之前的历史。
	if child.ResumeMode == model.ResumeResume {
		type prefixRow struct {
			stepID    int
			parentSeq sql.NullInt64
			nodeName  string
			eventType string
			content   string
			payload   string
			status    string
			timestamp int64
		}

		rows, err := tx.QueryContext(ctx, `SELECT
			step_id,parent_seq,node_name,event_type,content,payload,status,timestamp
			FROM events WHERE run_id=? AND step_id<? ORDER BY seq`, parentID, fromStep)
		if err != nil {
			return err
		}
		var prefix []prefixRow
		for rows.Next() {
			var p prefixRow
			if err := rows.Scan(&p.stepID, &p.parentSeq, &p.nodeName, &p.eventType,
				&p.content, &p.payload, &p.status, &p.timestamp); err != nil {
				rows.Close()
				return err
			}
			prefix = append(prefix, p)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for i, p := range prefix {
			var parent any
			if p.parentSeq.Valid {
				parent = p.parentSeq.Int64
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO events
				(run_id,seq,step_id,parent_seq,node_name,event_type,content,payload,status,timestamp)
				VALUES (?,?,?,?,?,?,?,?,?,?)`,
				child.ID, int64(i+1), p.stepID, parent, p.nodeName, p.eventType,
				p.content, p.payload, p.status, p.timestamp,
			); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO checkpoints (run_id,step_id,state,created_at)
			SELECT ?, step_id, state, created_at FROM checkpoints
			WHERE run_id=? AND step_id<=? ORDER BY step_id DESC LIMIT 1`,
			child.ID, parentID, fromStep,
		); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func scanRun(scanner rowScanner) (*model.Run, error) {
	var r model.Run
	var metadata, resumeMode string
	var finished sql.NullInt64

	err := scanner.Scan(
		&r.ID, &r.ParentRunID, &r.ForkFromStep, &r.AgentName, &r.Title, &r.Input,
		&r.Status, &metadata, &r.Override, &r.ResumeURL, &resumeMode,
		&r.CreatedAt, &finished,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if metadata == "" {
		metadata = "{}"
	}
	r.Metadata = json.RawMessage(metadata)
	r.ResumeMode = resumeMode
	if finished.Valid {
		v := finished.Int64
		r.FinishedAt = &v
	}
	return &r, nil
}

func scanEvent(scanner rowScanner) (*model.Event, error) {
	var e model.Event
	var parent sql.NullInt64
	var payload string

	err := scanner.Scan(
		&e.ID, &e.RunID, &e.Seq, &e.StepID, &parent, &e.NodeName,
		&e.EventType, &e.Content, &payload, &e.Status, &e.Timestamp,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if payload == "" {
		payload = "{}"
	}
	if parent.Valid {
		v := parent.Int64
		e.ParentSeq = &v
	}
	e.Payload = json.RawMessage(payload)
	return &e, nil
}

func nullI64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
```

#### 2.3 `[新增] backend/internal/store/store_test.go`

这个测试锁死 fork 最关键的两条语义：**resume 只复制 fork 点之前的历史**、**checkpoint 跟着子 run 走**。

```go
package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"backend/internal/model"
)

func TestForkCopiesHistoryBeforeStep(t *testing.T) {
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	parent := &model.Run{
		ID: "run_parent", AgentName: "test", Title: "parent",
		Status: model.StatusRunning, CreatedAt: model.NowMS(),
		ResumeMode: model.ResumeResume, ResumeURL: "http://example.com/resume",
	}
	if err := st.CreateRun(ctx, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvents(ctx, parent.ID, []model.Event{
		{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"},
		{NodeName: "LLM", EventType: "thought", StepID: 2, Content: "two"},
		{NodeName: "Tool", EventType: "action", StepID: 3, Content: "three"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCheckpoint(ctx, parent.ID, 3, json.RawMessage(`{"next_step":3}`)); err != nil {
		t.Fatal(err)
	}

	child := &model.Run{
		ID: "run_child", ParentRunID: parent.ID, ForkFromStep: 3,
		AgentName: parent.AgentName, Title: "child",
		Status: model.StatusRunning, CreatedAt: model.NowMS(),
		ResumeMode: model.ResumeResume, ResumeURL: parent.ResumeURL,
	}
	if err := st.ForkRun(ctx, parent.ID, 3, child); err != nil {
		t.Fatal(err)
	}

	events, err := st.ListEvents(ctx, child.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("want 2 prefix events (step 1,2), got %d", len(events))
	}
	if events[0].Seq != 1 || events[1].Seq != 2 {
		t.Fatalf("prefix seq should be renumbered from 1, got %d,%d", events[0].Seq, events[1].Seq)
	}

	cp, err := st.GetCheckpoint(ctx, child.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if string(cp) != `{"next_step":3}` {
		t.Fatalf("checkpoint copied wrong: %s", cp)
	}
}
```

**为什么这么设计：**

- `seq` 由服务端在事务里分配，客户端无法伪造顺序，断线续传也有可靠游标。
- `(run_id, seq)` 唯一索引 + `(run_id, seq)` 查询索引，覆盖"按 run 拉历史"的主路径。
- `ForkRun` 用事务：创建子 run、复制前缀、复制 checkpoint 要么全成功，要么全回滚，不会出现"有 run 没历史"的半成品。
- `step_id < fromStep`（严格小于）是 fork 语义的核心：**fork 点本身由 Agent 重新执行**，子 run 里不会残留父 run 的旧 action。
- `replay` 模式不复制历史，因为 Agent 会从第 1 步重放，复制会重复。
- 单连接 + WAL + busy_timeout：SQLite 并发写不报错，代价是写串行；MVP 的写入量（每秒几条到几十条）完全够。

**验收：**

```bash
cd backend
go test ./internal/store -run TestForkCopiesHistoryBeforeStep -v
```

测试应输出 `PASS`。如果失败，优先检查 `ForkRun` 里 `step_id<?` 的筛选和 checkpoint 复制 SQL。

---

### Step 3 开放写入 API（约 1 天）

这一步让外部 Agent 第一次能真正把事件打进来。

> **中间态提醒**：Step 3 会重写 `main.go`，旧的 `/api/run`、`/api/fork` 不再注册，当前前端在 Step 6 之前会暂时打不开。建议在独立 git 分支上完成 Step 3~6；如果必须保持旧页面可用，先把旧 handler 挪到 `legacy.go` 并继续挂载，Step 6 切换完再删。

#### 3.1 `[新增] backend/internal/api/server.go`

```go
package api

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"backend/internal/config"
	"backend/internal/hub"
	"backend/internal/store"
)

type Server struct {
	cfg     config.Config
	store   store.Store
	hub     *hub.Hub
	mux     *http.ServeMux
	handler http.Handler
}

func New(cfg config.Config, st store.Store, h *hub.Hub) *Server {
	s := &Server{cfg: cfg, store: st, hub: h, mux: http.NewServeMux()}
	s.routes()
	s.handler = s.withCORS(s.mux)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// ---- Agent 写入（需要 API Key）----
	s.mux.HandleFunc("POST /api/v1/runs", s.requireKey(s.handleCreateRun))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/events", s.requireKey(s.handleAppendEvents))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/checkpoint", s.requireKey(s.handleCheckpoint))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/finish", s.requireKey(s.handleFinish))

	// ---- Web / SDK 读取（MVP 公开，靠不可猜的 run_id）----
	s.mux.HandleFunc("GET /api/v1/runs", s.handleListRuns)
	s.mux.HandleFunc("GET /api/v1/runs/{id}", s.handleGetRun)
	s.mux.HandleFunc("GET /api/v1/runs/{id}/events", s.handleListEvents)

	// Step 4 会打开这一行：
	// s.mux.HandleFunc("GET /api/v1/runs/{id}/stream", s.handleStream)

	// Step 5 会打开这两行：
	// s.mux.HandleFunc("POST /api/v1/runs/{id}/fork", s.requireKey(s.handleFork))
	// if s.cfg.EnableDemo {
	// 	s.mux.HandleFunc("POST /api/v1/demo/runs", s.handleDemoRun)
	// }
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		for _, allowed := range s.cfg.AllowOrigins {
			if origin != "" && (allowed == "*" || allowed == origin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
				break
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.APIKey)) != 1 {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or invalid API key")
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}
```

#### 3.2 `[新增] backend/internal/hub/hub.go`

虽然真正消费实时流是在 Step 4，但 Step 3 的写入接口已经要往 Hub 里发布事件，所以先把 Hub 建出来。它很薄：一个 map + 读写锁，不持久化，不阻塞写路径。

```go
package hub

import (
	"sync"

	"backend/internal/model"
)

type Hub struct {
	mu   sync.RWMutex
	subs map[string]map[chan model.Event]struct{}
}

func New() *Hub {
	return &Hub{subs: make(map[string]map[chan model.Event]struct{})}
}

// Subscribe 返回一个事件通道和取消函数。
// 取消只做删除、不 close，避免与 Publish 发生 send-on-closed-channel。
func (h *Hub) Subscribe(runID string) (<-chan model.Event, func()) {
	ch := make(chan model.Event, 128)

	h.mu.Lock()
	if h.subs[runID] == nil {
		h.subs[runID] = make(map[chan model.Event]struct{})
	}
	h.subs[runID][ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		delete(h.subs[runID], ch)
		if len(h.subs[runID]) == 0 {
			delete(h.subs, runID)
		}
		h.mu.Unlock()
	}
}

func (h *Hub) Publish(runID string, e model.Event) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[runID] {
		select {
		case ch <- e:
		default:
			// 慢消费者丢弃这一条；前端断线重连时用 after_seq 补齐。
		}
	}
}
```

#### 3.3 `[新增] backend/internal/api/runs.go`

```go
package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"backend/internal/model"
	"backend/internal/store"
)

type createRunReq struct {
	AgentName  string          `json:"agent_name"`
	Title      string          `json:"title"`
	Input      string          `json:"input"`
	Metadata   json.RawMessage `json:"metadata"`
	ResumeURL  string          `json:"resume_url"`
	ResumeMode string          `json:"resume_mode"`
}

func (s *Server) handleCreateRun(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req createRunReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}

	req.AgentName = strings.TrimSpace(req.AgentName)
	if req.AgentName == "" {
		writeErr(w, http.StatusBadRequest, "agent_name_required", "agent_name is required")
		return
	}
	if req.ResumeMode == "" {
		req.ResumeMode = model.ResumeNone
	}
	switch req.ResumeMode {
	case model.ResumeNone, model.ResumeReplay, model.ResumeResume:
	default:
		writeErr(w, http.StatusBadRequest, "invalid_resume_mode",
			`resume_mode must be "none", "replay" or "resume"`)
		return
	}
	if req.ResumeMode != model.ResumeNone {
		if req.ResumeURL == "" || !validHTTPURL(req.ResumeURL) {
			writeErr(w, http.StatusBadRequest, "invalid_resume_url",
				"resume_url must be an absolute http(s) URL when resume_mode is enabled")
			return
		}
	}
	if len(req.Metadata) == 0 {
		req.Metadata = json.RawMessage(`{}`)
	}
	if len(req.Metadata) > 64*1024 {
		writeErr(w, http.StatusRequestEntityTooLarge, "metadata_too_large", "metadata must be <=64KB")
		return
	}

	run := &model.Run{
		ID:         model.NewRunID(),
		AgentName:  req.AgentName,
		Title:      strings.TrimSpace(req.Title),
		Input:      req.Input,
		Status:     model.StatusRunning,
		Metadata:   req.Metadata,
		ResumeURL:  req.ResumeURL,
		ResumeMode: req.ResumeMode,
		CreatedAt:  model.NowMS(),
	}
	if run.Title == "" {
		run.Title = run.AgentName
	}
	if err := s.store.CreateRun(r.Context(), run); err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, run)
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := s.store.ListRuns(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.store.GetRun(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, run)
}
```

#### 3.4 `[新增] backend/internal/api/events.go`

```go
package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"backend/internal/model"
	"backend/internal/store"
)

type appendEventsReq struct {
	Events []model.Event `json:"events"`
}

func (s *Server) handleAppendEvents(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)

	var req appendEventsReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if len(req.Events) == 0 || len(req.Events) > 100 {
		writeErr(w, http.StatusBadRequest, "invalid_batch", "events must contain 1..100 items")
		return
	}

	for i := range req.Events {
		e := &req.Events[i]
		if e.NodeName == "" || e.EventType == "" {
			writeErr(w, http.StatusBadRequest, "invalid_event",
				"node_name and event_type are required for every event")
			return
		}
		if len(e.Content) > 64*1024 || len(e.Payload) > 256*1024 {
			writeErr(w, http.StatusRequestEntityTooLarge, "event_too_large",
				"content must be <=64KB and payload <=256KB")
			return
		}
		// 这些字段只能由服务端分配，忽略客户端伪造值。
		e.ID = 0
		e.Seq = 0
		e.RunID = ""
	}

	saved, err := s.store.AppendEvents(r.Context(), runID, req.Events)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}

	// 先落状态再发布：保证前端收到 finish 后重新拉 run 时状态已经是 completed。
	finished := false
	for _, e := range saved {
		if e.EventType == "finish" {
			finished = true
			break
		}
	}
	if finished {
		now := model.NowMS()
		_ = s.store.SetRunStatus(r.Context(), runID, model.StatusCompleted, &now)
	}
	for _, e := range saved {
		s.hub.Publish(runID, e)
	}

	next := int64(1)
	if len(saved) > 0 {
		next = saved[len(saved)-1].Seq + 1
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"events":   saved,
		"next_seq": next,
	})
}

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
	events, err := s.store.ListEvents(r.Context(), r.PathValue("id"), after)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleFinish(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Status string `json:"status"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)

	status := req.Status
	if status == "" {
		status = model.StatusCompleted
	}
	switch status {
	case model.StatusCompleted, model.StatusFailed, model.StatusCanceled:
	default:
		writeErr(w, http.StatusBadRequest, "invalid_status",
			"status must be completed, failed or canceled")
		return
	}

	now := model.NowMS()
	if err := s.store.SetRunStatus(r.Context(), r.PathValue("id"), status, &now); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": status})
}

func (s *Server) handleCheckpoint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StepID int             `json:"step_id"`
		State  json.RawMessage `json:"state"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 300<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.StepID <= 0 || len(req.State) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_checkpoint",
			"step_id (>0) and state are required")
		return
	}
	if err := s.store.SaveCheckpoint(r.Context(), r.PathValue("id"), req.StepID, req.State); err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
```

#### 3.5 `[重写] backend/main.go`

```go
package main

import (
	"log"
	"net/http"

	"backend/internal/api"
	"backend/internal/config"
	"backend/internal/hub"
	"backend/internal/store"
)

func main() {
	cfg := config.Load()

	st, err := store.OpenSQLite(cfg.DBPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer st.Close()

	h := hub.New()
	srv := api.New(cfg, st, h)

	log.Printf("🚀 Time-Machine API on %s (db=%s)", cfg.Addr, cfg.DBPath)
	if cfg.APIKey == "dev-key-change-me" {
		log.Printf("⚠️  正在使用默认开发 API Key，上线前请设置 TM_API_KEY")
	}
	if err := http.ListenAndServe(cfg.Addr, srv); err != nil {
		log.Fatal(err)
	}
}
```

#### 3.6 验收：没有前端也能跑通

启动：

```bash
cd backend
TM_API_KEY=dev-key-change-me go run .
```

另开一个终端（Git Bash）：

```bash
export KEY=dev-key-change-me
export API=http://localhost:8888

# 1. 创建 run
RUN=$(curl -s -X POST "$API/api/v1/runs" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"agent_name":"curl-agent","input":"查一下 CPU","resume_mode":"none"}' \
  | python -c "import sys,json; print(json.load(sys.stdin)['id'])")

echo "RUN=$RUN"

# 2. 上报事件
curl -s -X POST "$API/api/v1/runs/$RUN/events" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"events":[
    {"step_id":1,"node_name":"Input","event_type":"start","content":"收到任务"},
    {"step_id":2,"node_name":"LLM","event_type":"thought","content":"先看 CPU"},
    {"step_id":3,"node_name":"Tool","event_type":"action","content":"get_system_metrics()"}
  ]}'

# 3. 读回来
curl -s "$API/api/v1/runs/$RUN/events" | python -m json.tool
curl -s "$API/api/v1/runs" | python -m json.tool
```

此时数据库文件 `backend/time-machine.db` 已生成；重启进程后数据仍在。

**为什么这么设计：**

- 创建 run 和上报事件分开，Agent 可以先拿到 `run_id` 再执行，失败时也能关联到同一次运行。
- `POST /finish` 和 `event_type=finish` 两条结束路径都支持：愿意发事件的用事件，框架只给最终结果的用接口。
- 写入接口校验 body 大小、批量数量、事件大小，避免一个坏客户端把内存/磁盘打爆。
- `finish` 事件先改状态再发布，解决"前端收到最后一条事件后立刻拉 run 却还是 running"的竞态。
- 读接口公开是 MVP 折中；`run_id` 24 位十六进制不可猜，但这不是长期安全方案，第 8 步会补。

---

### Step 4 实时 SSE（约 0.5 天）

> Hub 已经在 Step 3 建好（写入接口要发布事件），这一节只加 SSE 读取端。

#### 4.1 `[新增] backend/internal/api/stream.go`

```go
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"backend/internal/model"
	"backend/internal/store"
)

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")

	_, err := s.store.GetRun(r.Context(), runID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming_unsupported", "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // 反向代理不缓冲
	w.WriteHeader(http.StatusOK)

	// 先订阅，再补历史：两步之间到达的事件会被通道接住，靠 seq 去重。
	ch, unsubscribe := s.hub.Subscribe(runID)
	defer unsubscribe()

	last := after
	history, err := s.store.ListEvents(r.Context(), runID, after)
	if err != nil {
		return
	}
	for _, e := range history {
		if e.Seq <= last {
			continue
		}
		writeSSE(w, e)
		last = e.Seq
	}
	flusher.Flush()

	// 历史补完后再确认一次状态，避免已结束的 run 让连接挂着。
	if cur, err := s.store.GetRun(r.Context(), runID); err == nil && isTerminal(cur.Status) {
		writeDone(w)
		flusher.Flush()
		return
	}

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-ch:
			if e.Seq <= last {
				continue
			}
			writeSSE(w, e)
			last = e.Seq
			flusher.Flush()
			if e.EventType == "finish" {
				writeDone(w)
				flusher.Flush()
				return
			}
		case <-ticker.C:
			// 兜底：Agent 调了 /finish 但没有发 finish 事件时，轮询状态结束连接。
			cur, err := s.store.GetRun(r.Context(), runID)
			if err == nil && isTerminal(cur.Status) {
				if evs, err := s.store.ListEvents(r.Context(), runID, last); err == nil {
					for _, e := range evs {
						writeSSE(w, e)
						last = e.Seq
					}
				}
				writeDone(w)
				flusher.Flush()
				return
			}
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func isTerminal(status string) bool {
	return status == model.StatusCompleted ||
		status == model.StatusFailed ||
		status == model.StatusCanceled
}

func writeSSE(w io.Writer, e model.Event) {
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "data: %s\n\n", data)
}

func writeDone(w io.Writer) {
	fmt.Fprint(w, "data: {\"type\":\"done\"}\n\n")
}
```

#### 4.2 `[修改] backend/internal/api/server.go`

打开 Step 3 里预留的那行：

```go
s.mux.HandleFunc("GET /api/v1/runs/{id}/stream", s.handleStream)
```

#### 4.3 验收：两个终端看直播

终端 A：

```bash
curl -N "http://localhost:8888/api/v1/runs/$RUN/stream?after_seq=0"
```

终端 B（用 Step 3 的 `RUN` 和 `KEY`）：

```bash
curl -s -X POST "http://localhost:8888/api/v1/runs/$RUN/events" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"events":[
    {"step_id":4,"node_name":"Tool","event_type":"observation","content":"cpu=99%","parent_seq":3},
    {"step_id":5,"node_name":"Output","event_type":"finish","content":"建议扩容"}
  ]}'
```

终端 A 应依次看到：历史事件 → 两条新事件 → `{"type":"done"}` 并自动断开。

再测断线续传：

```bash
curl -N "http://localhost:8888/api/v1/runs/$RUN/stream?after_seq=3"
```

只应收到 `seq > 3` 的事件。

**为什么这么设计：**

- **先订阅、再读历史**，两步之间到达的事件不会丢；重复的靠 `e.Seq <= last` 去重。反过来（先读历史再订阅）会有一个明确的丢事件窗口。
- `after_seq` 是断线重连的唯一游标，前端重连时传最后收到的 `seq` 即可。
- 3 秒轮询兜底 `/finish` 这种"只改状态、不发事件"的结束方式；正常有 `finish` 事件时立即发 `done`，不用等轮询。
- `: ping` 是 SSE 注释帧，保持连接不被中间层掐断，前端解析时自然忽略。
- 通道满时丢弃而不是阻塞：防止一个卡住的浏览器拖垮整个写入路径；丢的代价由 `after_seq` 重连补回来。
- `X-Accel-Buffering: no` 对 Nginx 很重要，否则事件会被缓冲到连接结束才一次性吐出。

---

### Step 5 真正的 Fork / 定点重试（约 1.5 天）

这一步把"假分支"换成"创建子 run + 读 checkpoint + 回调 Agent"。

#### 5.1 `[新增] backend/internal/api/fork.go`

```go
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"backend/internal/model"
	"backend/internal/store"
)

type forkReq struct {
	FromStep int    `json:"from_step"`
	Override string `json:"override"`
}

type resumePayload struct {
	Event          string          `json:"event"`
	RunID          string          `json:"run_id"`
	ParentRunID    string          `json:"parent_run_id"`
	ForkFromStep   int             `json:"fork_from_step"`
	CheckpointStep int             `json:"checkpoint_step,omitempty"`
	Mode           string          `json:"mode"`
	Override       string          `json:"override"`
	Checkpoint     json.RawMessage `json:"checkpoint,omitempty"`
	IngestURL      string          `json:"ingest_url"`
	StreamURL      string          `json:"stream_url"`
}

func (s *Server) handleFork(w http.ResponseWriter, r *http.Request) {
	parentID := r.PathValue("id")

	parent, err := s.store.GetRun(r.Context(), parentID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if parent.ResumeMode == model.ResumeNone || parent.ResumeURL == "" {
		writeErr(w, http.StatusConflict, "resume_not_supported",
			"this run's agent did not register a resume_url; fork cannot be executed")
		return
	}

	var req forkReq
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.FromStep <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_from_step", "from_step must be > 0")
		return
	}
	if len(req.Override) > 32*1024 {
		writeErr(w, http.StatusRequestEntityTooLarge, "override_too_large", "override must be <=32KB")
		return
	}

	ok, err := s.store.HasStep(r.Context(), parent.ID, req.FromStep)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusBadRequest, "step_not_found", "from_step does not exist in this run")
		return
	}

	// resume 模式找 <= from_step 的最近快照；replay 模式不需要。
	checkpointStep := 0
	var checkpoint json.RawMessage
	if parent.ResumeMode == model.ResumeResume {
		checkpointStep, checkpoint, err = s.store.GetLatestCheckpoint(r.Context(), parent.ID, req.FromStep)
		if errors.Is(err, store.ErrNotFound) {
			checkpointStep, checkpoint, err = 0, nil, nil
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
	}

	child := &model.Run{
		ID:           model.NewRunID(),
		ParentRunID:  parent.ID,
		ForkFromStep: req.FromStep,
		AgentName:    parent.AgentName,
		Title:        parent.Title + " · fork",
		Input:        parent.Input,
		Status:       model.StatusRunning,
		Metadata:     parent.Metadata,
		Override:     req.Override,
		ResumeURL:    parent.ResumeURL,
		ResumeMode:   parent.ResumeMode,
		CreatedAt:    model.NowMS(),
	}
	if len(child.Metadata) == 0 {
		child.Metadata = json.RawMessage(`{}`)
	}

	if err := s.store.ForkRun(r.Context(), parent.ID, req.FromStep, child); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}

	// 立刻返回子 run，不等 Agent；前端可以马上跳到子 run 的实时页面。
	go s.resumeAgent(child, parent.ID, checkpointStep, checkpoint, req.Override)
	writeJSON(w, http.StatusCreated, child)
}

func (s *Server) resumeAgent(child *model.Run, parentID string, checkpointStep int, checkpoint json.RawMessage, override string) {
	base := strings.TrimRight(s.cfg.PublicBaseURL, "/")
	payload := resumePayload{
		Event:          "run.forked",
		RunID:          child.ID,
		ParentRunID:    parentID,
		ForkFromStep:   child.ForkFromStep,
		CheckpointStep: checkpointStep,
		Mode:           child.ResumeMode,
		Override:       override,
		Checkpoint:     checkpoint,
		IngestURL:      base + "/api/v1/runs/" + child.ID + "/events",
		StreamURL:      base + "/api/v1/runs/" + child.ID + "/stream",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		s.markRunFailed(child.ID, "encode resume payload: "+err.Error())
		return
	}

	// 只要求 Agent 尽快接受，不等待它跑完。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, child.ResumeURL, bytes.NewReader(body))
	if err != nil {
		s.markRunFailed(child.ID, "build resume request: "+err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TM-Event", "run.forked")
	req.Header.Set("User-Agent", "time-machine/0.1")

	client := &http.Client{
		Timeout: 15 * time.Second,
		// 不跟随重定向，降低 SSRF 风险。
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		s.markRunFailed(child.ID, "resume callback failed: "+err.Error())
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.markRunFailed(child.ID, "resume callback returned HTTP "+resp.Status)
	}
}

// markRunFailed 把"平台侧失败"也变成一条可视化事件，用户不用去翻服务端日志。
func (s *Server) markRunFailed(runID, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 先写错误事件并推送，再改状态：避免 SSE 的轮询恰好看到 failed 后提前收尾，
	// 导致前端错过了这条说明失败原因的 error 事件。
	saved, err := s.store.AppendEvents(ctx, runID, []model.Event{{
		NodeName:  "Platform",
		EventType: "error",
		Content:   message,
		Status:    "error",
	}})
	if err == nil {
		for _, e := range saved {
			s.hub.Publish(runID, e)
		}
	}

	now := model.NowMS()
	_ = s.store.SetRunStatus(ctx, runID, model.StatusFailed, &now)
}
```

#### 5.2 `[新增] backend/internal/api/demo.go`

保留现在的"一键看效果"，但改成走新的存储和 SSE：

```go
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"backend/internal/model"
)

func (s *Server) handleDemoRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)
	if req.Query == "" {
		req.Query = "查一下服务器故障"
	}

	run := &model.Run{
		ID:         model.NewRunID(),
		AgentName:  "demo-agent",
		Title:      "示例运行",
		Input:      req.Query,
		Status:     model.StatusRunning,
		Metadata:   json.RawMessage(`{"demo":true}`),
		ResumeMode: model.ResumeNone,
		CreatedAt:  model.NowMS(),
	}
	if err := s.store.CreateRun(r.Context(), run); err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}

	go s.playDemo(run.ID, req.Query)
	writeJSON(w, http.StatusAccepted, run)
}

func (s *Server) playDemo(runID, query string) {
	steps := []model.Event{
		{NodeName: "Input", EventType: "start", Content: "收到用户指令: " + query, StepID: 1},
		{NodeName: "LLM", EventType: "thought", Content: "分析用户意图，决定调用系统工具...", StepID: 2},
		{NodeName: "Tool", EventType: "action", Content: "执行命令: get_system_metrics", StepID: 3},
		{NodeName: "Tool", EventType: "observation", Content: "CPU 99%, MEM 61%", StepID: 3},
		{NodeName: "LLM", EventType: "thought", Content: "获取到 CPU 99%，正在生成排障方案...", StepID: 4},
		{NodeName: "Output", EventType: "finish", Content: "服务器 CPU 过高，建议清理缓存并扩容。", StepID: 5},
	}

	var prevSeq int64
	var prevStep int
	for _, e := range steps {
		time.Sleep(600 * time.Millisecond)

		// observation 连到同一步的 action 上，演示 parent_seq 的用法。
		if e.EventType == "observation" && e.StepID == prevStep {
			p := prevSeq
			e.ParentSeq = &p
		}
		if e.EventType == "finish" {
			now := model.NowMS()
			_ = s.store.SetRunStatus(context.Background(), runID, model.StatusCompleted, &now)
		}

		saved, err := s.store.AppendEvents(context.Background(), runID, []model.Event{e})
		if err != nil {
			return
		}
		for _, x := range saved {
			s.hub.Publish(runID, x)
			prevSeq = x.Seq
			prevStep = x.StepID
		}
	}
}
```

#### 5.3 `[修改] backend/internal/api/server.go`

在 `routes()` 里，把 Step 3 预留的注释换成真实注册：

```go
	// ---- Fork / 内置 demo ----
	s.mux.HandleFunc("POST /api/v1/runs/{id}/fork", s.requireKey(s.handleFork))
	if s.cfg.EnableDemo {
		s.mux.HandleFunc("POST /api/v1/demo/runs", s.handleDemoRun)
	}
```

#### 5.4 验收：先用一个 20 行的假 Agent 看回调

`tmp_receiver.py`（临时文件，放仓库外或 `examples/` 下都行）：

```python
import json
from http.server import BaseHTTPRequestHandler, HTTPServer


class H(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(n).decode("utf-8")
        print("\n=== resume callback ===")
        print(json.dumps(json.loads(body), indent=2, ensure_ascii=False))
        self.send_response(202)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b'{"accepted":true}')


HTTPServer(("127.0.0.1", 9000), H).serve_forever()
```

终端 A：

```bash
python tmp_receiver.py
```

终端 B：

```bash
export KEY=dev-key-change-me
export API=http://localhost:8888

RUN=$(curl -s -X POST "$API/api/v1/runs" \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"agent_name":"fork-test","input":"查 CPU","resume_url":"http://localhost:9000/resume","resume_mode":"resume"}' \
  | python -c "import sys,json; print(json.load(sys.stdin)['id'])")

curl -s -X POST "$API/api/v1/runs/$RUN/events" \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"events":[
    {"step_id":1,"node_name":"Input","event_type":"start","content":"开始"},
    {"step_id":2,"node_name":"LLM","event_type":"thought","content":"计划"},
    {"step_id":3,"node_name":"Tool","event_type":"action","content":"原工具调用"}
  ]}'

curl -s -X POST "$API/api/v1/runs/$RUN/checkpoint" \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"step_id":3,"state":{"messages":["..."],"next_step":3}}'

CHILD=$(curl -s -X POST "$API/api/v1/runs/$RUN/fork" \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"from_step":3,"override":"改用只读命令"}' \
  | python -c "import sys,json; print(json.load(sys.stdin)['id'])")

echo "CHILD=$CHILD"
curl -s "$API/api/v1/runs/$CHILD/events" | python -m json.tool
```

预期：

- 终端 A 打印出完整的 resume payload，`checkpoint_step=3`，`checkpoint` 是你存的状态；
- 子 run 只有 step 1、2 两条事件（step 3 由 Agent 重新执行）；
- 子 run 的 `resume_mode` 是 `resume`，`parent_run_id` 指向父 run；
- 如果把 `resume_url` 改成一个不存在的端口再 fork，子 run 会被标为 `failed`，并出现一条 `Platform` 的 `error` 事件。

**为什么这么设计：**

- **先返回子 run，再异步回调。** 浏览器不用等 Agent 接受；Agent 慢也不会卡住 HTTP 请求。
- **回调只要求 2xx，不要求完成。** Agent 真正的续跑是异步的，平台通过事件流观察。
- **`checkpoint_step` 单独给出。** 如果精确步骤没有快照，平台会退回到最近的快照，Agent 需要知道这个快照对应哪一步，才能决定从哪里接。
- **失败也变成事件。** 回调连不上、返回 500，都会在网页上以 `Platform / error` 节点呈现，排障不需要看服务端日志。
- **不跟随重定向。** 降低 SSRF；真正的域名白名单在第 8 步补。
- **`replay` 模式不复制历史。** Agent 从头重放，平台不能替它保留旧事件，否则会重复。

---

### Step 6 前端改造（约 2 天）

目标：运行列表 → 点进工作台 → 实时画图 → 点节点 → 修改 → fork 到子 run。

#### 6.1 `[新增] frontend/lib/types.ts`

```ts
export type RunStatus = 'running' | 'completed' | 'failed' | 'canceled';
export type ResumeMode = 'none' | 'replay' | 'resume';

export interface Run {
  id: string;
  parent_run_id?: string;
  fork_from_step?: number;
  agent_name: string;
  title: string;
  input: string;
  status: RunStatus;
  metadata?: unknown;
  override?: string;
  resume_mode: ResumeMode;
  created_at: number;
  finished_at?: number;
}

export interface TraceEvent {
  id: number;
  run_id: string;
  seq: number;
  step_id: number;
  parent_seq?: number;
  node_name: string;
  event_type: string;
  content: string;
  payload?: unknown;
  status: string;
  timestamp: number;
}
```

#### 6.2 `[新增] frontend/lib/api.ts`

```ts
import type { Run, TraceEvent } from './types';

export const API_BASE = process.env.NEXT_PUBLIC_TM_API ?? 'http://localhost:8888';

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, {
    ...init,
    headers: { 'Content-Type': 'application/json', ...(init?.headers ?? {}) },
    cache: 'no-store',
  });
  if (!res.ok) {
    let message = `${res.status} ${res.statusText}`;
    try {
      const body = await res.json();
      message = body?.error?.message ?? message;
    } catch {
      // 非 JSON 错误，保留状态码
    }
    throw new Error(message);
  }
  return res.json() as Promise<T>;
}

export async function listRuns(): Promise<Run[]> {
  const data = await request<{ runs: Run[] }>('/api/v1/runs');
  return data.runs;
}

export function getRun(id: string): Promise<Run> {
  return request<Run>(`/api/v1/runs/${id}`);
}

export async function listEvents(id: string, afterSeq = 0): Promise<TraceEvent[]> {
  const data = await request<{ events: TraceEvent[] }>(
    `/api/v1/runs/${id}/events?after_seq=${afterSeq}`,
  );
  return data.events;
}

// 浏览器写操作走 Next BFF，Key 不暴露在前端 bundle 里。
export async function forkRun(runID: string, fromStep: number, override: string): Promise<Run> {
  const res = await fetch(`/api/runs/${runID}/fork`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ from_step: fromStep, override }),
  });
  if (!res.ok) {
    let message = `${res.status} ${res.statusText}`;
    try {
      const body = await res.json();
      message = body?.error?.message ?? message;
    } catch {
      // ignore
    }
    throw new Error(message);
  }
  return res.json() as Promise<Run>;
}

// 手写 SSE 解析：便于 AbortController 取消，不依赖 EventSource 的自动重连。
export async function streamRun(
  runID: string,
  afterSeq: number,
  onEvent: (event: TraceEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const res = await fetch(
    `${API_BASE}/api/v1/runs/${runID}/stream?after_seq=${afterSeq}`,
    { headers: { Accept: 'text/event-stream' }, signal, cache: 'no-store' },
  );
  if (!res.ok || !res.body) {
    throw new Error(`stream failed: ${res.status}`);
  }

  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';

  while (true) {
    const { done, value } = await reader.read();
    if (done) break;

    buffer += decoder.decode(value, { stream: true });
    const frames = buffer.split('\n\n');
    buffer = frames.pop() ?? '';

    for (const frame of frames) {
      const line = frame.split('\n').find((l) => l.startsWith('data: '));
      if (!line) continue;
      const raw = line.slice(6).trim();
      if (!raw) continue;

      const msg = JSON.parse(raw) as TraceEvent | { type: 'done' };
      if ('type' in msg && msg.type === 'done') {
        return;
      }
      onEvent(msg as TraceEvent);
    }
  }
}
```

#### 6.3 `[新增] frontend/components/StatusBadge.tsx`

```tsx
import type { Run } from '@/lib/types';

const STYLES: Record<Run['status'], string> = {
  running: 'bg-blue-100 text-blue-700',
  completed: 'bg-green-100 text-green-700',
  failed: 'bg-red-100 text-red-700',
  canceled: 'bg-gray-100 text-gray-600',
};

export function StatusBadge({ status }: { status: Run['status'] }) {
  return (
    <span className={`rounded px-2 py-0.5 text-xs ${STYLES[status] ?? STYLES.canceled}`}>
      {status}
    </span>
  );
}
```

#### 6.4 `[新增] frontend/components/TraceGraph.tsx`

关键改动：**x 轴用 `seq` 而不是 `step_id`**。fork 后子 run 会重新执行同一个 `step_id`，用 `step_id` 会让新旧节点重叠；`seq` 是服务端单调递增的，天然不冲突。

```tsx
'use client';

import { useMemo } from 'react';
import ReactFlow, {
  Background,
  Controls,
  MarkerType,
  type Edge,
  type Node,
} from 'reactflow';
import 'reactflow/dist/style.css';
import type { TraceEvent } from '@/lib/types';

const LANE: Record<string, number> = {
  start: 0,
  thought: 150,
  action: 300,
  observation: 450,
  error: 600,
  finish: 750,
};

const STYLE: Record<string, { bg: string; border: string }> = {
  start: { bg: '#ffffff', border: '#cbd5e1' },
  thought: { bg: '#f5f3ff', border: '#a78bfa' },
  action: { bg: '#e0f2fe', border: '#38bdf8' },
  observation: { bg: '#ecfdf5', border: '#34d399' },
  error: { bg: '#fef2f2', border: '#f87171' },
  finish: { bg: '#fefce8', border: '#facc15' },
};

export function TraceGraph({
  events,
  visibleCount,
  selectedSeq,
  onSelect,
}: {
  events: TraceEvent[];
  visibleCount: number;
  selectedSeq: number | null;
  onSelect: (event: TraceEvent) => void;
}) {
  const visible = useMemo(
    () => events.slice(0, visibleCount),
    [events, visibleCount],
  );

  const { nodes, edges } = useMemo(() => {
    const nodes: Node[] = visible.map((e) => {
      const style = STYLE[e.event_type] ?? STYLE.start;
      return {
        id: `e-${e.seq}`,
        position: { x: (e.seq - 1) * 260, y: LANE[e.event_type] ?? 150 },
        data: {
          event: e,
          label: (
            <div className="w-[150px] text-center">
              <div className="text-[10px] uppercase tracking-wide text-gray-400">
                {e.node_name}
              </div>
              <div className="text-xs font-semibold">{e.event_type}</div>
              <div className="mt-1 line-clamp-2 text-[10px] text-gray-500">
                {e.content}
              </div>
            </div>
          ),
        },
        style: {
          width: 170,
          borderRadius: 8,
          background: style.bg,
          border:
            selectedSeq === e.seq
              ? '2px solid #d946ef'
              : `1px solid ${style.border}`,
          boxShadow:
            selectedSeq === e.seq
              ? '0 0 0 3px rgba(217,70,239,0.15)'
              : 'none',
        },
      };
    });

    const bySeq = new Map(visible.map((e) => [e.seq, e]));
    const edges: Edge[] = [];

    visible.forEach((e, i) => {
      if (i === 0) return;
      // 有 parent_seq 就连到指定父节点（并行/工具返回），否则链到上一条。
      const parent = e.parent_seq ? bySeq.get(e.parent_seq) : visible[i - 1];
      if (!parent) return;

      edges.push({
        id: `edge-${parent.seq}-${e.seq}`,
        source: `e-${parent.seq}`,
        target: `e-${e.seq}`,
        animated: e.status === 'error',
        markerEnd: { type: MarkerType.ArrowClosed },
        style: { stroke: e.status === 'error' ? '#f87171' : '#b1b1b7' },
      });
    });

    return { nodes, edges };
  }, [visible, selectedSeq]);

  return (
    <ReactFlow
      nodes={nodes}
      edges={edges}
      fitView
      onNodeClick={(_, node) => onSelect((node.data as { event: TraceEvent }).event)}
    >
      <Background color="#ccc" gap={16} />
      <Controls />
    </ReactFlow>
  );
}
```

#### 6.5 `[重写] frontend/app/page.tsx`（运行列表）

把现在 `page.tsx` 里的画布代码整体搬到下一步的 `runs/[id]/page.tsx`，这里换成列表。

```tsx
'use client';

import { useCallback, useEffect, useState } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { listRuns, API_BASE } from '@/lib/api';
import type { Run } from '@/lib/types';
import { StatusBadge } from '@/components/StatusBadge';

export default function Home() {
  const router = useRouter();
  const [runs, setRuns] = useState<Run[]>([]);
  const [error, setError] = useState('');
  const [starting, setStarting] = useState(false);

  const refresh = useCallback(async () => {
    try {
      setRuns(await listRuns());
      setError('');
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const startDemo = async () => {
    setStarting(true);
    setError('');
    try {
      const res = await fetch(`${API_BASE}/api/v1/demo/runs`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ query: '查一下服务器故障' }),
      });
      if (!res.ok) throw new Error(await res.text());
      const run: Run = await res.json();
      router.push(`/runs/${run.id}`);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setStarting(false);
    }
  };

  const demoEnabled = process.env.NEXT_PUBLIC_TM_DEMO === '1';

  return (
    <div className="min-h-screen bg-gray-50 p-8 text-gray-900">
      <div className="mx-auto max-w-4xl">
        <div className="flex items-center justify-between">
          <div>
            <h1 className="text-2xl font-bold">⏳ Time Machine</h1>
            <p className="mt-1 text-sm text-gray-500">Agent 轨迹回放与定点重试</p>
          </div>
          <div className="flex gap-2">
            <button onClick={() => void refresh()} className="rounded border px-3 py-2 text-sm">
              刷新
            </button>
            {demoEnabled && (
              <button
                onClick={startDemo}
                disabled={starting}
                className="rounded bg-blue-600 px-3 py-2 text-sm text-white disabled:bg-gray-400"
              >
                {starting ? '创建中…' : '运行示例 Agent'}
              </button>
            )}
          </div>
        </div>

        {error && <p className="mt-4 rounded bg-red-50 p-3 text-sm text-red-700">{error}</p>}

        <div className="mt-6 grid gap-3">
          {runs.length === 0 && (
            <p className="text-sm text-gray-400">
              还没有运行记录。调用 POST /api/v1/runs，或点上面的示例。
            </p>
          )}
          {runs.map((run) => (
            <Link
              key={run.id}
              href={`/runs/${run.id}`}
              className="block rounded-lg border bg-white p-4 hover:border-blue-400"
            >
              <div className="flex items-center justify-between">
                <div>
                  <div className="font-semibold">{run.title}</div>
                  <div className="mt-1 text-xs text-gray-500">
                    {run.agent_name} · {run.id}
                  </div>
                </div>
                <div className="flex items-center gap-3 text-xs text-gray-500">
                  {run.parent_run_id && (
                    <span className="text-fuchsia-600">fork of {run.parent_run_id}</span>
                  )}
                  <StatusBadge status={run.status} />
                </div>
              </div>
            </Link>
          ))}
        </div>
      </div>
    </div>
  );
}
```

#### 6.6 `[新增] frontend/app/runs/[id]/page.tsx`（Suspense 外壳）

Next 16 开了 `cacheComponents: true`，`useParams` 在构建期无法解析动态 id 时会挂起，必须放在 `Suspense` 边界内，否则 `next build` 会报 "URL data in a Client Component outside of Suspense"。所以页面拆成两层：这层是 Server Component，只负责 Suspense；真正的客户端工作台在下一节。

```tsx
import { Suspense } from 'react';
import { RunWorkspace } from './workspace';

export default function RunPage() {
  return (
    <Suspense
      fallback={<div className="p-8 text-sm text-gray-500">加载运行…</div>}
    >
      <RunWorkspace />
    </Suspense>
  );
}
```

#### 6.7 `[新增] frontend/app/runs/[id]/workspace.tsx`（工作台客户端组件）

这是原来 `page.tsx` 的进化版：保留画布、时间轴、节点编辑，换成新的 API 和 fork。

```tsx
'use client';

import { useCallback, useEffect, useState } from 'react';
import Link from 'next/link';
import { useParams, useRouter } from 'next/navigation';
import { forkRun, getRun, listEvents, streamRun } from '@/lib/api';
import type { Run, TraceEvent } from '@/lib/types';
import { TraceGraph } from '@/components/TraceGraph';
import { StatusBadge } from '@/components/StatusBadge';

export default function RunWorkspace() {
  const { id } = useParams<{ id: string }>();
  const router = useRouter();

  const [run, setRun] = useState<Run | null>(null);
  const [events, setEvents] = useState<TraceEvent[]>([]);
  const [parentStepEvents, setParentStepEvents] = useState<TraceEvent[]>([]);
  const [selected, setSelected] = useState<TraceEvent | null>(null);
  const [visible, setVisible] = useState(0);
  const [following, setFollowing] = useState(true);
  const [override, setOverride] = useState('');
  const [forking, setForking] = useState(false);
  const [error, setError] = useState('');

  // 拉 run 元信息（标题、状态、resume_mode）
  useEffect(() => {
    let alive = true;
    getRun(id)
      .then((r) => {
        if (alive) setRun(r);
      })
      .catch((e) => setError(e instanceof Error ? e.message : String(e)));
    return () => {
      alive = false;
    };
  }, [id]);

  // 订阅事件：从 0 开始，服务端会先补历史再推实时，前端按 seq 去重。
  useEffect(() => {
    const ctrl = new AbortController();
    setEvents([]);
    setSelected(null);
    setVisible(0);
    setFollowing(true);
    setError('');

    streamRun(id, 0, (e) => {
      setEvents((prev) => {
        if (prev.some((x) => x.seq === e.seq)) return prev;
        return [...prev, e].sort((a, b) => a.seq - b.seq);
      });
    }, ctrl.signal)
      .catch((e) => {
        if (!ctrl.signal.aborted) setError(e instanceof Error ? e.message : String(e));
      })
      .finally(() => {
        if (!ctrl.signal.aborted) {
          getRun(id).then(setRun).catch(() => {});
        }
      });

    return () => ctrl.abort();
  }, [id]);

  // 跟随最新：用户没有手动拖时间轴时，自动展开到最新事件。
  useEffect(() => {
    if (following) setVisible(events.length);
  }, [events.length, following]);

  // 子 run 显示父 run 在 fork 点的原内容，方便对比。
  useEffect(() => {
    if (!run?.parent_run_id || !run.fork_from_step) {
      setParentStepEvents([]);
      return;
    }
    listEvents(run.parent_run_id)
      .then((evs) => setParentStepEvents(evs.filter((e) => e.step_id === run.fork_from_step)))
      .catch(() => setParentStepEvents([]));
  }, [run?.parent_run_id, run?.fork_from_step]);

  const doFork = useCallback(async () => {
    if (!run || !selected) return;
    setForking(true);
    setError('');
    try {
      const child = await forkRun(run.id, selected.step_id, override);
      router.push(`/runs/${child.id}`);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setForking(false);
    }
  }, [run, selected, override, router]);

  const forkable = run?.resume_mode === 'resume' || run?.resume_mode === 'replay';

  return (
    <div className="flex h-screen w-screen bg-gray-50 text-gray-900">
      <aside className="w-96 overflow-y-auto border-r bg-white p-5 shadow-sm">
        <Link href="/" className="text-sm text-blue-600 hover:underline">
          ← 全部运行
        </Link>

        <h1 className="mt-3 text-xl font-bold">{run?.title ?? '加载中…'}</h1>

        {run && (
          <div className="mt-3 space-y-1 text-sm text-gray-600">
            <div>
              Agent: <span className="font-medium text-gray-900">{run.agent_name}</span>
            </div>
            <div>
              Run: <code className="text-xs">{run.id}</code>
            </div>
            <div>
              状态: <StatusBadge status={run.status} />
            </div>
            {run.parent_run_id && (
              <div>
                父运行:{' '}
                <Link className="text-fuchsia-600" href={`/runs/${run.parent_run_id}`}>
                  {run.parent_run_id}
                </Link>
              </div>
            )}
            {run.fork_from_step ? <div>分叉点: 第 {run.fork_from_step} 步</div> : null}
          </div>
        )}

        {run?.fork_from_step ? (
          <div className="mt-3 rounded border border-fuchsia-200 bg-fuchsia-50 p-2 text-xs">
            <div className="font-semibold text-fuchsia-800">
              父运行第 {run.fork_from_step} 步原内容
            </div>
            {parentStepEvents.length > 0 ? (
              parentStepEvents.map((e) => (
                <pre key={e.seq} className="mt-1 whitespace-pre-wrap text-gray-700">
                  {e.node_name}: {e.content}
                </pre>
              ))
            ) : (
              <div className="text-gray-500">无 / 加载中</div>
            )}
            {run.override && (
              <div className="mt-2 text-gray-700">
                <span className="font-semibold">本次干预:</span> {run.override}
              </div>
            )}
          </div>
        ) : null}

        <hr className="my-4" />

        <h2 className="font-semibold">节点详情</h2>
        {selected ? (
          <div className="mt-3 space-y-3 rounded bg-gray-50 p-3 text-sm">
            <div>
              <strong>{selected.node_name}</strong> · {selected.event_type}
            </div>
            <pre className="max-h-40 overflow-auto whitespace-pre-wrap rounded border bg-white p-2 text-xs">
              {selected.content}
            </pre>
            <div className="text-xs text-gray-500">
              step {selected.step_id} · seq {selected.seq}
            </div>

            <label className="block pt-2 text-sm font-semibold text-fuchsia-700">
              修改并从这里重跑
            </label>
            <textarea
              className="h-24 w-full rounded border border-fuchsia-300 p-2 text-xs"
              value={override}
              onChange={(e) => setOverride(e.target.value)}
              placeholder="给 Agent 的干预指令（Agent 会从该步的 checkpoint 恢复后使用）"
            />
            <button
              onClick={() => void doFork()}
              disabled={!forkable || forking}
              className="w-full rounded bg-fuchsia-600 py-2 text-white disabled:bg-gray-400"
            >
              {forking ? '创建分支中…' : '从此刻分叉重跑'}
            </button>
            {!forkable && (
              <p className="text-xs text-amber-700">
                该 Agent 未声明 resume_url（resume_mode=none），无法分叉执行。
              </p>
            )}
          </div>
        ) : (
          <p className="mt-3 text-sm text-gray-400">点击图上的节点开始调试</p>
        )}

        {error && <p className="mt-3 rounded bg-red-50 p-2 text-xs text-red-700">{error}</p>}
      </aside>

      <main className="relative flex flex-1 flex-col">
        <div className="flex-1">
          <TraceGraph
            events={events}
            visibleCount={visible}
            selectedSeq={selected?.seq ?? null}
            onSelect={(e) => {
              setSelected(e);
              setOverride(e.content);
            }}
          />
        </div>

        <div className="flex items-center gap-3 border-t bg-white p-4">
          <input
            type="range"
            min={0}
            max={events.length}
            value={visible}
            onChange={(e) => {
              setFollowing(false);
              setVisible(Number(e.target.value));
            }}
            className="h-2 flex-1 cursor-pointer appearance-none rounded-lg bg-gray-200 accent-fuchsia-600"
          />
          <span className="w-24 text-right text-xs text-gray-500">
            {visible}/{events.length}
          </span>
          {!following && (
            <button
              onClick={() => setFollowing(true)}
              className="rounded border px-2 py-1 text-xs"
            >
              回到最新
            </button>
          )}
        </div>
      </main>
    </div>
  );
}
```

#### 6.8 `[新增] frontend/app/api/runs/[id]/fork/route.ts`（BFF）

浏览器的写操作不直接带 Key，而是打到 Next 的服务端路由，由服务端注入：

```ts
import { NextRequest, NextResponse } from 'next/server';

const BACKEND = process.env.TM_BACKEND_URL ?? 'http://localhost:8888';

export async function POST(
  req: NextRequest,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const body = await req.text();

  const res = await fetch(
    `${BACKEND}/api/v1/runs/${encodeURIComponent(id)}/fork`,
    {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Bearer ${process.env.TM_API_KEY ?? ''}`,
      },
      body,
      cache: 'no-store',
    },
  );

  const text = await res.text();
  return new NextResponse(text, {
    status: res.status,
    headers: {
      'Content-Type': res.headers.get('Content-Type') ?? 'application/json',
    },
  });
}
```

> **安全提醒**：这个 BFF 目前没有用户鉴权，任何能访问网页的人都能触发 fork（用的是服务端 Key）。单机自用没问题；一旦公网部署，必须先加登录/会话校验，或者把 fork 做成需要一次性 token 的操作。见 8.5。

#### 6.9 验收

1. 后端和前端都启动：

```bash
# 终端 1
cd backend
TM_API_KEY=dev-key-change-me go run .

# 终端 2
cd frontend
npm run dev
```

2. 打开 `http://localhost:3000`，点"运行示例 Agent"，应跳到 `/runs/run_xxx`，画布逐条长出 6 个节点，时间轴自动走到最后。

3. 拖时间轴回退，图会只显示前 N 条；点"回到最新"恢复跟随。

4. 点节点，右侧显示内容；示例 run 的 `resume_mode=none`，fork 按钮禁用并给出提示。

5. fork 的完整验收要等 Step 7 的参考 Agent（或 Step 5 的假 receiver + 手动上报）；如果你已经做了 Step 7，用参考 Agent 跑一个 run，点第 2 步的节点、改内容、点 fork：应跳转到子 run，子 run 先显示 step 1 的历史，然后实时长出 step 2、3 的新事件；侧栏显示父 run 第 2 步原内容。

**前端设计说明：**

- **x 轴用 `seq`**，解决 fork 后同一个 `step_id` 的新旧节点重叠问题。
- **SSE 用 `fetch` + `AbortController`**，而不是 `EventSource`：可以取消、可以带 `after_seq`、不会自动重连导致重复历史。
- **事件去重按 `seq`**，断线重连/重复推送都安全。
- **fork 走 BFF**，`TM_API_KEY` 只存在于 Next 服务端环境变量，不进入浏览器 bundle。
- **父运行对比**：子 run 的 `parent_run_id` + `fork_from_step` 足够定位原节点，不需要额外接口。
- **`following` 状态**：用户一旦拖动时间轴就停止自动跟随，避免"看到一半被新事件拽走"。

---

### Step 7 Python SDK + 参考 Agent（约 1.5 天）

这一步让接入从"手写 curl"变成"import 就能用"，并给出一个真正支持 resume 的 Agent，用来端到端验证 fork。

#### 7.1 `[新增] sdks/python/timemachine/__init__.py`

```python
from __future__ import annotations

import json
import time
import urllib.error
import urllib.request
from contextlib import contextmanager
from typing import Any, Iterator


class TimeMachineError(RuntimeError):
    """平台返回非 2xx，或网络不可达。"""


class Client:
    def __init__(self, base_url: str, api_key: str, timeout: float = 10.0) -> None:
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.timeout = timeout

    def _request(self, method: str, path: str, body: dict[str, Any] | None = None) -> Any:
        data = None if body is None else json.dumps(body).encode("utf-8")
        req = urllib.request.Request(
            self.base_url + path,
            data=data,
            method=method,
            headers={
                "Content-Type": "application/json",
                "Authorization": f"Bearer {self.api_key}",
            },
        )
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                raw = resp.read()
                return json.loads(raw) if raw else None
        except urllib.error.HTTPError as exc:
            detail = exc.read().decode("utf-8", errors="replace")
            raise TimeMachineError(f"HTTP {exc.code}: {detail}") from exc
        except urllib.error.URLError as exc:
            raise TimeMachineError(f"request failed: {exc.reason}") from exc

    def start_run(
        self,
        agent_name: str,
        input: str,
        *,
        title: str = "",
        metadata: dict[str, Any] | None = None,
        resume_url: str | None = None,
        resume_mode: str = "none",
    ) -> "Run":
        payload: dict[str, Any] = {
            "agent_name": agent_name,
            "input": input,
            "title": title or agent_name,
            "metadata": metadata or {},
            "resume_mode": resume_mode,
        }
        if resume_url:
            payload["resume_url"] = resume_url
        data = self._request("POST", "/api/v1/runs", payload)
        return Run(self, data["id"])

    def get_run(self, run_id: str) -> dict[str, Any]:
        return self._request("GET", f"/api/v1/runs/{run_id}")

    def list_events(self, run_id: str, after_seq: int = 0) -> list[dict[str, Any]]:
        data = self._request("GET", f"/api/v1/runs/{run_id}/events?after_seq={after_seq}")
        return data["events"]


class Run:
    def __init__(self, client: Client, run_id: str) -> None:
        self.client = client
        self.id = run_id

    def event(
        self,
        node_name: str,
        event_type: str,
        content: str,
        *,
        step_id: int | None = None,
        parent_seq: int | None = None,
        payload: dict[str, Any] | None = None,
        status: str = "ok",
    ) -> dict[str, Any]:
        body = {
            "events": [
                {
                    "node_name": node_name,
                    "event_type": event_type,
                    "content": content,
                    "step_id": step_id or 0,
                    "parent_seq": parent_seq,
                    "payload": payload or {},
                    "status": status,
                    "timestamp": int(time.time() * 1000),
                }
            ]
        }
        data = self.client._request("POST", f"/api/v1/runs/{self.id}/events", body)
        return data["events"][0]

    def checkpoint(self, step_id: int, state: dict[str, Any]) -> None:
        self.client._request(
            "POST",
            f"/api/v1/runs/{self.id}/checkpoint",
            {"step_id": step_id, "state": state},
        )

    def finish(self, status: str = "completed") -> None:
        self.client._request("POST", f"/api/v1/runs/{self.id}/finish", {"status": status})

    @contextmanager
    def step(
        self,
        node_name: str,
        event_type: str = "action",
        payload: dict[str, Any] | None = None,
    ) -> Iterator[dict[str, Any]]:
        """可选糖：自动发 action + observation/error。

        用法：
            with run.step("Tool:search") as s:
                s["result"] = search(...)
        """
        started = time.time()
        action = self.event(node_name, event_type, f"开始执行 {node_name}", payload=payload)
        info: dict[str, Any] = {"event": action, "result": None}
        try:
            yield info
        except Exception as exc:
            self.event(node_name, "error", repr(exc), parent_seq=action["seq"], status="error")
            raise
        else:
            self.event(
                node_name,
                "observation",
                f"完成，用时 {time.time() - started:.2f}s",
                parent_seq=action["seq"],
                payload={"result": info["result"]},
            )


__all__ = ["Client", "Run", "TimeMachineError"]
```

#### 7.2 `[新增] sdks/python/pyproject.toml`

```toml
[build-system]
requires = ["setuptools>=68"]
build-backend = "setuptools.build_meta"

[project]
name = "timemachine-sdk"
version = "0.1.0"
description = "Time Machine agent trace SDK"
requires-python = ">=3.10"

[tool.setuptools]
packages = ["timemachine"]
```

安装：

```bash
cd sdks/python
pip install -e .
```

#### 7.3 `[新增] examples/resumable_agent/main.py`

这个 Agent 演示了接入方需要做的全部三件事：创建 run 时注册 `resume_url`、在每个可 fork 的步骤前存 checkpoint、实现 `/resume` 从 checkpoint 续跑。

```python
import asyncio
import os

import uvicorn
from fastapi import FastAPI, Request

from timemachine import Client, Run

TM_BASE = os.environ.get("TM_BASE", "http://localhost:8888")
TM_KEY = os.environ["TM_API_KEY"]
PUBLIC_URL = os.environ.get("PUBLIC_URL", "http://localhost:9000")

tm = Client(TM_BASE, TM_KEY)
app = FastAPI(title="resumable-agent-demo")

# 防止同一个 run 被重复续跑（平台只调一次，但人工重放/网络重试要防）。
_ACTIVE: set[str] = set()
_TASKS: set[asyncio.Task] = set()


def spawn(coro) -> None:
    """持有任务引用，避免 create_task 的返回值被 GC。"""
    task = asyncio.create_task(coro)
    _TASKS.add(task)
    task.add_done_callback(_TASKS.discard)


async def execute(run_id: str, state: dict) -> None:
    if run_id in _ACTIVE:
        return
    _ACTIVE.add(run_id)
    try:
        run = Run(tm, run_id)
        override = state.pop("override", "")
        applied = False

        while state.get("next_step", 1) <= 3:
            step = state["next_step"]

            if override and not applied:
                # 在恢复的那一步打一条 start 事件，网页上能一眼看到干预点。
                run.event("User (Forked)", "start", f"人工干预: {override}", step_id=step)
                state["plan"] = override
                applied = True

            if step == 1:
                run.checkpoint(1, state)  # 执行第 1 步之前的状态
                plan = state.get("plan") or f"诊断: {state['query']}"
                run.event("LLM", "thought", f"规划路径: {plan}", step_id=1)
                state["plan"] = plan
                state["next_step"] = 2
                await asyncio.sleep(0.4)

            elif step == 2:
                run.checkpoint(2, state)  # 执行第 2 步之前的状态
                action = run.event(
                    "Tool",
                    "action",
                    f"get_system_metrics(params={state['plan']})",
                    step_id=2,
                )
                await asyncio.sleep(0.6)
                observation = "cpu=99%, mem=61%"
                state.setdefault("observations", []).append(observation)
                run.event(
                    "Tool",
                    "observation",
                    observation,
                    step_id=2,
                    parent_seq=action["seq"],
                )
                state["next_step"] = 3
                await asyncio.sleep(0.3)

            else:
                run.checkpoint(3, state)
                last = state.get("observations", ["无观测"])[-1]
                hint = f"（按干预「{override}」）" if override else ""
                run.event(
                    "Output",
                    "finish",
                    f"结论{hint}: {last}；建议先清理缓存。",
                    step_id=3,
                )
                run.finish("completed")
                state["next_step"] = 4
    finally:
        _ACTIVE.discard(run_id)


@app.post("/run")
async def start(request: Request):
    body = await request.json()
    query = body.get("query", "查一下服务器为什么变慢")

    run = tm.start_run(
        "resumable-demo",
        query,
        title=f"可续跑示例: {query[:24]}",
        metadata={"framework": "fastapi-demo"},
        resume_url=f"{PUBLIC_URL}/resume",
        resume_mode="resume",
    )
    state = {"query": query, "plan": None, "observations": [], "next_step": 1}
    spawn(execute(run.id, state))
    return {"run_id": run.id}


@app.post("/resume")
async def resume(request: Request):
    """平台 fork 时回调这里。必须尽快返回 2xx，然后异步续跑。"""
    body = await request.json()
    run_id = body["run_id"]
    state = dict(body.get("checkpoint") or {})

    if not state:
        # 兜底：没有 checkpoint 就从头重放。真实项目应改成从自己的持久化里取状态。
        state = {
            "query": "未提供状态，基于干预指令重放",
            "plan": None,
            "observations": [],
            "next_step": 1,
        }

    state["override"] = body.get("override") or ""
    spawn(execute(run_id, state))
    return {"accepted": True, "run_id": run_id}


if __name__ == "__main__":
    uvicorn.run(app, host="0.0.0.0", port=9000)
```

#### 7.4 `[新增] examples/resumable_agent/requirements.txt`

```text
fastapi>=0.115
uvicorn[standard]>=0.30
```

#### 7.5 跑通端到端

```bash
# 终端 1：平台
# 注意：TM_ALLOW_PRIVATE_CALLBACKS 是 Step 8 才加的安全开关；
# Step 7 阶段还没有它，写了也会被忽略，不影响 localhost 回调。
cd backend
TM_API_KEY=dev-key-change-me TM_ALLOW_PRIVATE_CALLBACKS=1 go run .

# 终端 2：参考 Agent
cd examples/resumable_agent
pip install -r requirements.txt
export TM_API_KEY=dev-key-change-me
export PUBLIC_URL=http://localhost:9000
python main.py

# 终端 3：发起一次运行
curl -s -X POST http://localhost:9000/run \
  -H "Content-Type: application/json" \
  -d '{"query":"查一下服务器为什么变慢"}' | python -m json.tool
```

打开网页（Step 6）的 `/runs/<返回的 run_id>`：

1. 应看到事件实时出现：Input → LLM → Tool(action) → Tool(observation) → Output；
2. 点第 2 步的节点，修改文本框为"改用只读命令，不要重启服务"，点 fork；
3. 页面跳到子 run：先显示 step 1 的历史，然后 `User (Forked)`、新的 Tool 调用、新的 Output 依次出现；
4. 侧栏"父运行第 2 步原内容"显示原来的工具调用，"本次干预"显示你输入的内容；
5. 子 run 完成后，父 run 仍保留原轨迹，可来回切换。

#### 7.6 TypeScript / Node Agent 的最小接入

SDK 结构相同，给一个可以直接粘的版本（`sdks/ts/timemachine.ts`）：

```ts
export type EmitOptions = {
  stepId?: number;
  parentSeq?: number;
  payload?: unknown;
  status?: 'ok' | 'error';
};

export class TimeMachine {
  constructor(
    private baseUrl: string,
    private apiKey: string,
  ) {}

  private async req(path: string, init?: RequestInit): Promise<any> {
    const res = await fetch(this.baseUrl.replace(/\/$/, '') + path, {
      ...init,
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Bearer ${this.apiKey}`,
        ...(init?.headers ?? {}),
      },
    });
    if (!res.ok) throw new Error(`${res.status} ${await res.text()}`);
    return res.json();
  }

  async startRun(agentName: string, input: string, opts?: {
    title?: string;
    metadata?: unknown;
    resumeUrl?: string;
    resumeMode?: 'none' | 'replay' | 'resume';
  }) {
    return this.req('/api/v1/runs', {
      method: 'POST',
      body: JSON.stringify({
        agent_name: agentName,
        input,
        title: opts?.title ?? agentName,
        metadata: opts?.metadata ?? {},
        resume_url: opts?.resumeUrl,
        resume_mode: opts?.resumeMode ?? 'none',
      }),
    });
  }

  async emit(runId: string, nodeName: string, eventType: string, content: string, opts: EmitOptions = {}) {
    return this.req(`/api/v1/runs/${runId}/events`, {
      method: 'POST',
      body: JSON.stringify({
        events: [{
          node_name: nodeName,
          event_type: eventType,
          content,
          step_id: opts.stepId ?? 0,
          parent_seq: opts.parentSeq,
          payload: opts.payload ?? {},
          status: opts.status ?? 'ok',
        }],
      }),
    });
  }

  async checkpoint(runId: string, stepId: number, state: unknown) {
    return this.req(`/api/v1/runs/${runId}/checkpoint`, {
      method: 'POST',
      body: JSON.stringify({ step_id: stepId, state }),
    });
  }

  async finish(runId: string, status: 'completed' | 'failed' | 'canceled' = 'completed') {
    return this.req(`/api/v1/runs/${runId}/finish`, {
      method: 'POST',
      body: JSON.stringify({ status }),
    });
  }
}
```

**SDK 设计说明：**

- 只用标准库（Python `urllib`），零依赖，接入方不需要为了埋点装一堆包。
- `step()` 上下文管理器是"糖"，不是必须；不想用就手写 `event()`。
- 每个事件一次 HTTP 请求，MVP 足够。高频场景（每秒几百条）再在 SDK 里加批量缓冲：`flush()` 每 100ms 或每 50 条发一次，协议不用变。
- 参考 Agent 用 `asyncio.create_task` 异步续跑；SDK 本身是同步的，在 async 里调用会短暂阻塞，demo 可以接受，生产建议用 `asyncio.to_thread` 或异步 SDK。

---

### Step 8 安全、限流、留存与部署（约 2 天）

MVP 能跑不等于能开放。这一节把"别人可以接"变成"别人乱接也不会把你打挂"。

#### 8.1 限流（按来源 IP）

先装依赖：

```bash
cd backend
go get golang.org/x/time/rate@latest
go mod tidy
```

`[新增] backend/internal/api/ratelimit.go`

```go
package api

import (
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

type limiterEntry struct {
	lim  *rate.Limiter
	seen time.Time
}

type limiterStore struct {
	mu      sync.Mutex
	entries map[string]*limiterEntry
	r       rate.Limit
	burst   int
}

func newDefaultLimiter() *limiterStore {
	return &limiterStore{
		entries: make(map[string]*limiterEntry),
		r:       rate.Every(50 * time.Millisecond), // 每 IP 20 req/s
		burst:   40,
	}
}

func (l *limiterStore) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	e, ok := l.entries[key]
	if !ok {
		e = &limiterEntry{lim: rate.NewLimiter(l.r, l.burst)}
		l.entries[key] = e
	}
	e.seen = now
	l.mu.Unlock()
	return e.lim.Allow()
}

// sweep 定期清理长时间不活跃的 IP，避免 map 无限增长。
func (l *limiterStore) sweep(maxIdle time.Duration) {
	cutoff := time.Now().Add(-maxIdle)
	l.mu.Lock()
	for k, e := range l.entries {
		if e.seen.Before(cutoff) {
			delete(l.entries, k)
		}
	}
	l.mu.Unlock()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
```

`[修改] backend/internal/api/server.go`

- `Server` 增加字段 `limiter *limiterStore`
- `New()` 里初始化，并启动清理协程：

```go
s.limiter = newDefaultLimiter()
go func() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		s.limiter.sweep(time.Hour)
	}
}()
```

- 增加中间件，并把 `s.handler` 改成三层：

```go
func (s *Server) rateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.limiter.allow(clientIP(r)) {
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many requests")
			return
		}
		next.ServeHTTP(w, r)
	})
}
```

```go
s.handler = s.withCORS(s.rateLimit(s.mux))
```

> `server.go` 的 import 里补上 `time`。生产多实例时，内存限流不共享，要换 Redis 令牌桶；单机 MVP 够了。

#### 8.2 回调 URL 的 SSRF 防护

`resume_url` 是用户可控的，平台会主动 POST 它，天然有 SSRF 风险。至少做三件事：协议白名单、域名白名单/私网拦截、不跟随重定向（后者在 `resumeAgent` 里已经做了）。

`[修改] backend/internal/config/config.go`

```go
type Config struct {
	// ... 原有字段
	AllowCallbackHosts    []string
	AllowPrivateCallbacks bool
}
```

```go
AllowCallbackHosts:    splitCSV(env("TM_CALLBACK_ALLOW_HOSTS", "")),
AllowPrivateCallbacks: env("TM_ALLOW_PRIVATE_CALLBACKS", "0") == "1",
```

```go
func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}
```

`[新增] backend/internal/api/callback.go`

```go
package api

import (
	"net"
	"net/url"
	"strings"
)

// callbackAllowed 在创建 run 和真正回调前都调用。
func (s *Server) callbackAllowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return false
	}

	// 1) 显式白名单优先
	if len(s.cfg.AllowCallbackHosts) > 0 {
		host := strings.ToLower(u.Hostname())
		for _, allowed := range s.cfg.AllowCallbackHosts {
			if strings.ToLower(strings.TrimSpace(allowed)) == host {
				return true
			}
		}
		return false
	}

	// 2) 本地开发放行私网（默认关闭）
	if s.cfg.AllowPrivateCallbacks {
		return true
	}

	// 3) 默认拒绝 loopback / 私网 / link-local / 0.0.0.0
	ips, err := net.LookupIP(u.Hostname())
	if err != nil {
		return false
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return false
		}
	}
	return true
}
```

`[修改] backend/internal/api/runs.go` 的创建逻辑：

```go
if req.ResumeMode != model.ResumeNone {
	if req.ResumeURL == "" || !validHTTPURL(req.ResumeURL) {
		writeErr(w, http.StatusBadRequest, "invalid_resume_url", "...")
		return
	}
	if !s.callbackAllowed(req.ResumeURL) {
		writeErr(w, http.StatusBadRequest, "resume_url_not_allowed",
			"resume_url host is not allowed; set TM_CALLBACK_ALLOW_HOSTS, or TM_ALLOW_PRIVATE_CALLBACKS=1 for local dev")
		return
	}
}
```

`[修改] backend/internal/api/fork.go` 的 `resumeAgent` 开头：

```go
if !s.callbackAllowed(child.ResumeURL) {
	s.markRunFailed(child.ID, "resume_url is no longer allowed")
	return
}
```

本地开发（参考 Agent 在 `localhost:9000`）需要：

```bash
TM_ALLOW_PRIVATE_CALLBACKS=1 go run .
```

生产环境不要开这个开关；用 `TM_CALLBACK_ALLOW_HOSTS=agent.example.com` 精确放行。

#### 8.3 心跳清理与留存

`[新增] backend/internal/store/janitor.go`

```go
package store

import (
	"context"
	"time"
)

// ReapStaleRuns 把"创建超过 idleBeforeMS 且最近没有事件"的 running run 标为 failed。
// 场景：Agent 进程崩了、网络断了，run 会永远停在 running。
func (s *SQLite) ReapStaleRuns(ctx context.Context, idleBeforeMS int64) (int64, error) {
	now := time.Now().UnixMilli()
	res, err := s.db.ExecContext(ctx, `UPDATE runs
		SET status='failed', finished_at=?
		WHERE status='running'
		  AND created_at < ?
		  AND NOT EXISTS (
			SELECT 1 FROM events e
			WHERE e.run_id = runs.id AND e.timestamp > ?
		  )`, now, idleBeforeMS, idleBeforeMS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteRunsOlderThan 删除过期 run；events/checkpoints 由外键级联删除。
func (s *SQLite) DeleteRunsOlderThan(ctx context.Context, beforeMS int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE created_at < ?`, beforeMS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
```

`[修改] backend/main.go`，在 `OpenSQLite` 后启动 janitor：

```go
go func() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, _ = st.ReapStaleRuns(ctx, model.NowMS()-30*60*1000)                 // 30 分钟无事件
		_, _ = st.DeleteRunsOlderThan(ctx, model.NowMS()-30*24*60*60*1000)     // 保留 30 天
		cancel()
	}
}()
```

对应 import：`context`、`time`、`backend/internal/model`。

> 留存天数和空闲阈值做成环境变量（`TM_RETENTION_DAYS`、`TM_IDLE_MINUTES`）更好；这里写死是为了让代码一眼能看懂。

#### 8.4 回调签名（可选但推荐）

平台到 Agent 的回调目前只靠网络可达性。多租户/公网部署时建议加 HMAC：

```go
mac := hmac.New(sha256.New, []byte(secret))
mac.Write(body)
sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
req.Header.Set("X-TM-Signature", sig)
```

Agent 侧用同一个 secret 验签。secret 在创建 run 时由 Agent 传入（例如 `resume_secret`），平台存库；如果担心落库明文，用 KMS/环境密钥加密。MVP 可以先不做，但要在对外文档里说明"回调没有签名，请只暴露给可信平台"。

#### 8.5 多租户演进（下一步，不在 MVP）

单 API Key 只适合自己用。要开放给多个团队时，按下面顺序改：

1. **加项目和 Key 表**

```sql
CREATE TABLE projects (
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE api_keys (
  key_hash   TEXT PRIMARY KEY,   -- argon2id/bcrypt 哈希，不存明文
  project_id TEXT NOT NULL,
  scopes     TEXT NOT NULL DEFAULT 'write',
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
);

ALTER TABLE runs ADD COLUMN project_id TEXT NOT NULL DEFAULT 'default';
CREATE INDEX idx_runs_project_created ON runs (project_id, created_at DESC);
```

2. **鉴权中间件**：用 Key 查 `api_keys`，把 `project_id` 放进 `context`；所有 Store 查询带 `project_id`，防止跨项目读。
3. **读鉴权**：网页登录（NextAuth/Clerk）后，由 BFF 带用户 token 调后端；或生成有时效的分享 token（`?share=...`），只读单个 run。
4. **回调白名单按项目配置**：`TM_CALLBACK_ALLOW_HOSTS` 变成项目级字段。
5. **配额**：每项目每日 run 数、事件数、存储量；超限返回 429/402。

#### 8.6 可观测性

最少加三样：

- **结构化日志**：`log/slog`，每条请求带 `request_id`、`run_id`、`status`、`latency_ms`。
- **指标**：`/metrics` 暴露 `runs_created_total`、`events_ingested_total`、`streams_active`、`fork_callbacks_total{result}`。
- **告警**：回调失败率、SSE 连接数、SQLite 文件大小、5xx 比例。

请求日志中间件骨架：

```go
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		slog.Info("http",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", clientIP(r),
			"ms", time.Since(start).Milliseconds(),
		)
	})
}
```

#### 8.7 部署

`[新增] backend/Dockerfile`

```dockerfile
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/tm .

FROM alpine:3.20
WORKDIR /app
COPY --from=build /out/tm /app/tm
ENV TM_ADDR=:8888 TM_DB=/data/time-machine.db
VOLUME ["/data"]
EXPOSE 8888
ENTRYPOINT ["/app/tm"]
```

> 基础镜像版本按你本机 `go version` 调整；`go.mod` 写的是 1.26 就对应 1.26 的镜像。

`[新增] frontend/Dockerfile`

```dockerfile
FROM node:22-alpine AS deps
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci

FROM node:22-alpine AS build
WORKDIR /app
COPY --from=deps /app/node_modules ./node_modules
COPY . .
ARG NEXT_PUBLIC_TM_API=""
ARG NEXT_PUBLIC_TM_DEMO="0"
ENV NEXT_PUBLIC_TM_API=$NEXT_PUBLIC_TM_API \
    NEXT_PUBLIC_TM_DEMO=$NEXT_PUBLIC_TM_DEMO
RUN npm run build

FROM node:22-alpine
WORKDIR /app
ENV NODE_ENV=production
COPY --from=build /app/.next/standalone ./
COPY --from=build /app/.next/static ./.next/static
COPY --from=build /app/public ./public
EXPOSE 3000
CMD ["node", "server.js"]
```

这个 Dockerfile 要求 `frontend/next.config.ts` 加一行：

```ts
const nextConfig: NextConfig = {
  output: 'standalone',
  // ... 原有配置
};
```

`docker-compose.yml`（根目录）

```yaml
services:
  backend:
    build: ./backend
    environment:
      TM_API_KEY: ${TM_API_KEY}
      TM_PUBLIC_URL: ${TM_PUBLIC_URL}
      TM_ALLOW_ORIGINS: ${TM_ALLOW_ORIGINS:-http://localhost:3000}
      TM_DEMO: ${TM_DEMO:-0}
      TM_CALLBACK_ALLOW_HOSTS: ${TM_CALLBACK_ALLOW_HOSTS:-}
    volumes:
      - tm-data:/data
    ports:
      - "8888:8888"

  frontend:
    build:
      context: ./frontend
      args:
        NEXT_PUBLIC_TM_API: ${NEXT_PUBLIC_TM_API}
        NEXT_PUBLIC_TM_DEMO: ${NEXT_PUBLIC_TM_DEMO:-0}
    environment:
      TM_BACKEND_URL: http://backend:8888
      TM_API_KEY: ${TM_API_KEY}
    ports:
      - "3000:3000"
    depends_on:
      - backend

volumes:
  tm-data:
```

Nginx 反向代理的 SSE 关键配置：

```nginx
location /api/v1/ {
    proxy_pass http://backend:8888;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_buffering off;
    proxy_cache off;
    proxy_read_timeout 3600s;
}
```

三个部署坑：

1. **`TM_PUBLIC_URL` 必须是 Agent 能访问到的地址**，不是 `localhost`。Agent 拿到的是这个前缀下的 `ingest_url`/`stream_url`。
2. **`NEXT_PUBLIC_*` 是构建时注入的**，改了要重新 `next build`。如果不想管，前后端同域部署，把 `NEXT_PUBLIC_TM_API` 设为空字符串，用 Nginx 把 `/api/v1` 反代到后端。
3. **SQLite 要放在持久卷**，并且只让一个后端进程写。多实例前先换 Postgres。

#### 8.8 对外文档

开放接口需要一份机器可读的契约。建议：

- 手写 `docs/openapi.yaml`（或从 handler 注释生成），覆盖 4.4 的接口；
- 后端加静态路由 `/openapi.yaml` 和 `/docs`（Swagger UI 静态文件）；
- 在 README 里放"5 分钟接入"和"支持 fork 的三个步骤"；
- 每个错误码配一个 curl 示例。

不用追求一次写全；先把创建 run、上报事件、SSE、fork 四个路径写清楚，第三方就能接。

---

### Step 9 验收与交付（约 1 天）

#### 9.1 端到端验收清单

| # | 场景 | 期望 | 怎么验 |
| --- | --- | --- | --- |
| 1 | 健康检查 | 200 `{"status":"ok"}` | `curl localhost:8888/healthz` |
| 2 | 外部创建 run | 201，返回 `run_` 开头的 id | Step 3 curl |
| 3 | 上报事件 | 201，`seq` 从 1 递增 | Step 3 curl |
| 4 | SSE 直播 | 历史 + 新事件 + `done` | Step 4 两个终端 |
| 5 | 断线续传 | `after_seq` 只返回之后的事件 | `curl -N ...?after_seq=3` |
| 6 | 持久化 | 重启后端，run 和事件还在 | 重启后 `GET /runs` |
| 7 | 运行列表 | 网页显示 agent、状态、fork 关系 | 打开 `/` |
| 8 | 实时画布 | 事件逐条出现，时间轴自动跟随 | 示例 run |
| 9 | 节点详情 | 点击显示 content / step / seq | 点节点 |
| 10 | 无 resume 的 fork | 409 `resume_not_supported` | 对 mode=none 的 run 调 fork |
| 11 | 有 resume 的 fork | 201 子 run；父前缀复制；回调收到 checkpoint | 参考 Agent + Step 5 |
| 12 | Agent 真正续跑 | 子 run 出现新 step 2/3 事件 | 参考 Agent |
| 13 | 回调不可达 | 子 run failed + Platform error 事件 | 把 resume_url 改成坏端口 |
| 14 | 鉴权 | 无 Key 写入 401 | `curl -X POST .../events` 不带头 |
| 15 | 限流 | 高频请求 429 | `for i in {1..100}; do curl ...; done` |
| 16 | 大小限制 | 超大 content 413 | 发 100KB content |
| 17 | CORS | 非白名单 Origin 不带 `Access-Control-Allow-Origin` | `curl -H "Origin: http://evil.com" -I` |
| 18 | 清理 | 30 分钟无事件的 running run 被标 failed | 手动改时间或等 |
| 19 | 留存 | 超过保留期的 run 被删除（级联） | 手动跑 SQL 验 |
| 20 | 前端写操作不泄露 Key | 浏览器 bundle 里搜不到 `TM_API_KEY` | `grep -r "dev-key" .next/static` |

#### 9.2 一次完整的"演示脚本"

把下面这段写进 `docs/DEMO.md`，以后给别人演示不用临时想：

```bash
# 1. 启动平台（本地）
cd backend && TM_API_KEY=dev-key-change-me TM_ALLOW_PRIVATE_CALLBACKS=1 go run .

# 2. 启动参考 Agent
cd examples/resumable_agent
TM_API_KEY=dev-key-change-me PUBLIC_URL=http://localhost:9000 python main.py

# 3. 发起运行
RUN_ID=$(curl -s -X POST localhost:9000/run \
  -H 'Content-Type: application/json' \
  -d '{"query":"查一下服务器为什么变慢"}' | python -c "import sys,json;print(json.load(sys.stdin)['run_id'])")
echo "打开 http://localhost:3000/runs/$RUN_ID"

# 4. 在网页上：点第 2 步 → 改内容 → fork → 观察子 run 实时长出来
```

#### 9.3 Definition of Done

- [ ] 一个新的 Agent 项目，只读 `docs/OPEN_PLATFORM_PLAN.md` 的 4.8 + 7.6，30 分钟内能接入并看到轨迹。
- [ ] 支持 fork 的 Agent 能在网页上完成一次"改第 N 步 → 子 run 续跑 → 结果可见"。
- [ ] 回调失败、Agent 崩溃、超大事件、错误 Key 都有明确错误/可见状态，不需要翻日志。
- [ ] 后端重启不丢数据；SQLite 文件有备份策略。
- [ ] 前端 `npm run build` 通过，后端 `go test ./...` 通过。
- [ ] 线上关闭 `TM_DEMO`，`TM_ALLOW_PRIVATE_CALLBACKS=0`，`TM_CALLBACK_ALLOW_HOSTS` 配好，CORS 不是 `*`。

#### 9.4 里程碑复盘

| 阶段 | 完成标志 | 建议时间 |
| --- | --- | --- |
| M1 | Step 1~4 完成，curl 能创建、上报、直播 | 第 1~3 天 |
| M2 | Step 5 + 7 完成，参考 Agent 能 fork 续跑 | 第 4~6 天 |
| M3 | Step 6 完成，网页端到端可用 | 第 7~8 天 |
| M4 | Step 8~9 完成，安全/部署/文档 | 第 9~11 天 |

---

## 附录 A：常见问题（FAQ）

**Q1：fork 按钮是灰的。**
`run.resume_mode === "none"`，说明创建 run 时没传 `resume_url`。看 `GET /api/v1/runs/{id}` 的 `resume_mode`；需要 Agent 在 `start_run` 时传 `resume_url` 和 `resume_mode="resume"`。

**Q2：点了 fork，子 run 立刻 failed，只有一条 Platform error。**
回调没打通。检查：
1. Agent 的 `/resume` 是否在 `PUBLIC_URL` 上可访问；
2. 平台能否访问该地址（Docker 里不能用 `localhost` 指宿主机，用 `host.docker.internal` 或容器网络）；
3. 本地开发是否设置了 `TM_ALLOW_PRIVATE_CALLBACKS=1`；
4. Agent 是否在 15 秒内返回 2xx。

**Q3：网页收不到实时事件。**
1. 浏览器 Network 里看 `/stream` 是否是 `text/event-stream` 且持续打开；
2. 反向代理是否开了缓冲（`proxy_buffering off`、`X-Accel-Buffering: no`）；
3. `TM_ALLOW_ORIGINS` 是否包含前端地址（`http://localhost:3000` 和 `http://127.0.0.1:3000` 是两个 Origin）。

**Q4：Next 的 fork 请求 401。**
`frontend/.env.local` 里的 `TM_API_KEY` 没设，或改了之后没重启 `npm run dev`。BFF 读的是服务端环境变量，不是 `NEXT_PUBLIC_*`。

**Q5：SQLite 报 `database is locked`。**
确认只有一个后端进程在写；`SetMaxOpenConns(1)` 已经避免进程内并发。不要用外部 GUI 工具长时间持有写事务。

**Q6：run 一直停在 running。**
Agent 崩了或没发 finish。Step 8 的 janitor 会在 30 分钟无事件后标 failed；也可以手动 `POST /finish`。

**Q7：fork 后子 run 少了 fork 点那一步。**
这是设计如此：平台只复制 `step_id < from_step`，fork 点本身由 Agent 用 override 重新执行。如果 Agent 没实现 resume，就会看起来"少了一步"。

**Q8：能不能不实现 `/resume`，只让平台重跑？**
不能。平台不知道 Agent 的模型上下文、工具副作用和外部资源。可以用 `resume_mode="replay"` 让 Agent 从头重放，但副作用要 Agent 自己保证幂等。

**Q9：事件里的 `payload` 会不会被网页渲染导致 XSS？**
React 默认转义文本；当前前端只把 `content` 放进文本节点，不 `dangerouslySetInnerHTML`。如果以后渲染 markdown/HTML，必须 sanitize。

**Q10：怎么处理重复上报？**
MVP 没有幂等键，网络重试可能产生重复事件。下一步给 events 加可空的 `client_event_id`，`UNIQUE(run_id, client_event_id)`，SDK 重试时复用同一个 id，服务端 `ON CONFLICT DO NOTHING` 并返回已有事件。

---

## 附录 B：后续路线（MVP 之后）

1. **框架适配器**：LangGraph callback handler、OpenAI Agents SDK、LlamaIndex、AutoGen。目标是把"埋点"降到一行初始化。
2. **OpenTelemetry 互通**：支持导入 `gen_ai.*` span，导出为 OTel trace；这样已有 OTel 埋点的 Agent 不用改。
3. **结构化 override**：现在 fork 传的是一段文字指令；下一步允许直接编辑该节点的 `payload`（例如工具参数的 JSON），作为 `override_payload` 原样传给 Agent，让"定点修改"更精确。
4. **步级对比**：父子 run 并排 diff，标出 token 数、耗时、工具参数差异。
5. **分享与嵌入**：只读分享链接、`/embed/runs/[id]` iframe、评论。
6. **多租户**：项目、成员、Key 管理、读鉴权、配额（见 8.5）。
7. **Postgres + 对象存储**：大 payload 放 S3/OSS，DB 只存引用。
8. **评估**：给 run 打标签、跑评测集、比较 fork 分支的成功率。
9. **托管执行（可选）**：如果以后想平台直接跑 Agent，再引入 worker/队列；这是另一个产品形态，不要和当前 push 模型混在一起。

---

## 附录 C：改造 diff 速查

| 文件 | 动作 | 关键点 |
| --- | --- | --- |
| `backend/main.go` | 重写 | 只做依赖装配：config → store → hub → api |
| `backend/go.mod` | 修改 | 加 `modernc.org/sqlite`、`golang.org/x/time`（限流） |
| `backend/internal/model/model.go` | 新增 | Run/Event 结构、状态常量、ID 生成 |
| `backend/internal/config/config.go` | 新增 | 环境变量 |
| `backend/internal/store/store.go` | 新增 | Store 接口 |
| `backend/internal/store/sqlite.go` | 新增 | 三张表 + fork 事务 |
| `backend/internal/store/store_test.go` | 新增 | fork 复制语义 |
| `backend/internal/store/janitor.go` | 新增 | 清理僵尸 run、留存 |
| `backend/internal/hub/hub.go` | 新增 | SSE 发布订阅 |
| `backend/internal/api/server.go` | 新增 | 路由、CORS、鉴权、限流、错误格式 |
| `backend/internal/api/runs.go` | 新增 | 创建/列表/详情 |
| `backend/internal/api/events.go` | 新增 | 批量事件、finish、checkpoint |
| `backend/internal/api/stream.go` | 新增 | SSE 历史 + 实时 + done |
| `backend/internal/api/fork.go` | 新增 | 子 run + 回调 + 失败事件 |
| `backend/internal/api/demo.go` | 新增 | 内置示例 Agent |
| `frontend/lib/types.ts` | 新增 | 与后端 JSON 对齐 |
| `frontend/lib/api.ts` | 新增 | REST + 手写 SSE |
| `frontend/components/TraceGraph.tsx` | 新增 | x 轴按 seq，parent_seq 连边 |
| `frontend/components/StatusBadge.tsx` | 新增 | 状态颜色 |
| `frontend/app/page.tsx` | 重写 | 运行列表 |
| `frontend/app/runs/[id]/page.tsx` | 新增 | Suspense 外壳（Next 16 cacheComponents 要求） |
| `frontend/app/runs/[id]/workspace.tsx` | 新增 | 工作台客户端组件 |
| `frontend/app/api/runs/[id]/fork/route.ts` | 新增 | BFF 注入 Key |
| `sdks/python/timemachine/__init__.py` | 新增 | Python SDK |
| `examples/resumable_agent/main.py` | 新增 | 可续跑参考 Agent |

---

## 附录 D：如果只有一天，先做哪三件事

1. **Step 1~3**：把 `main.go` 拆成 model/store/api，跑通 `POST /runs` + `POST /events` + `GET /events`。这一步完成后，外部 Agent 已经能"写进来"。
2. **Step 4**：加 SSE。用两个终端验证 `curl -N` 能实时收到。这一步完成后，"网页实时看"的数据源就有了。
3. **Step 6 的 6.1~6.4**：先把 `lib/api.ts` 和 `TraceGraph` 接到新接口，用 demo run 跑通画布。fork 按钮可以先禁用。

剩下的 fork 回调（Step 5）、SDK（Step 7）、安全和部署（Step 8）按顺序补。不要一开始就做多租户和框架适配器——先把"一条真实链路"跑通，再扩。



