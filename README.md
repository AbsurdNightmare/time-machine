# Time Machine

把任意 Agent 的一次任务运行，变成**可回放、可分叉、可定点重试**的可视化轨迹。

Time Machine 不是一个 Agent 运行时。它是一个开放平台：

- 你的 Agent 通过 HTTP 接口把每一步事件上报上来；
- 平台实时画成流程图，支持时间轴回放；
- 在任意步骤上修改内容并“从此刻分叉重跑”：平台创建一个子运行，把修改、真实的恢复点和 checkpoint 回调给你的 Agent，Agent 从那里继续执行，新轨迹实时出现在网页上。

后端 Go + SQLite，前端 Next.js 16 + React Flow，附带 Python SDK 和 8 步可续跑的 FastAPI 参考 Agent。

---

## 目录

- [特性](#特性)
- [架构](#架构)
- [快速开始](#快速开始)
- [接入一个 Agent](#接入一个-agent)
- [支持定点重试（fork）](#支持定点重试fork)
- [HTTP API](#http-api)
- [事件模型](#事件模型)
- [Python SDK](#python-sdk)
- [参考 Agent](#参考-agent)
- [环境变量](#环境变量)
- [项目结构](#项目结构)
- [开发与验收](#开发与验收)
- [安全与已知边界](#安全与已知边界)

---

## 特性

- **开放写入接口**：任何语言/框架的 Agent 都能通过 `POST /api/v1/runs/{id}/events` 上报轨迹。
- **实时可视化**：SSE 推送，React Flow 画布按事件顺序三列蛇形排布，支持时间轴回放。
- **克制的界面**：遵循七条「电影导演法则」，不使用装饰性 Emoji、彩色胶囊状态、阴影/渐变/模糊；用留白、字号层级和 1px 分割线分层。详见 [`docs/UI_DESIGN_RULES.md`](docs/UI_DESIGN_RULES.md)。
- **持久化**：SQLite 存储 Run / Event / Checkpoint，进程重启不丢数据；可按需开启敏感字段静态加密。
- **运行列表**：查看所有 Agent 的运行、状态、父子 fork 关系、子 Agent（`kind=subagent`）关系。
- **真正的定点重试**：checkpoint + 回调式 fork，不是“重新跑一遍”的假分支；恢复点、副作用和版本都写进契约。
- **不静默回退**：resume 找不到 checkpoint 时直接拒绝，不会偷偷从第 1 步重跑。
- **副作用确认**：checkpoint 可声明 `forkable`、`side_effects`；不可逆副作用和 replay 必须显式确认。
- **可安全重试**：run 创建、fork、事件、finish 都支持幂等键；回调带 HMAC 签名、时间戳和幂等头。
- **版本意识**：run / checkpoint 携带 `agent_version` 与 `schema_version`，由 Agent 在恢复时判断能否安全继续。
- **父子对比**：子 run 展示父 run 在分叉点的原内容和本次干预。
- **读接口保护**：设置 `TM_READ_KEY` 后读接口不再公开；前端通过同源 BFF 代理读取，浏览器拿不到 Key。
- **8 步参考 Agent**：FastAPI 示例，演示 checkpoint、HMAC 校验、幂等副作用台账、失败注入、resume、replay。

---

## 架构

```
                         ┌──────────────────────────────────┐
                         │  Agent（任意语言 / 框架）          │
                         │  LangGraph / 自研 / Python SDK    │
                         └───────┬──────────────────▲───────┘
              ① POST /runs        │                  │ ④ POST resume_url（签名回调）
              ② POST /events      │                  │
              ③ POST /checkpoint  ▼                  │
┌─────────────────────────────────────────────────────────────────┐
│                     Time Machine Backend (Go)                   │
│                                                                 │
│  ┌──────────────┐    ┌────────────────┐    ┌─────────────────┐  │
│  │  Ingest API  │───▶│     Store      │◀───│ Fork Controller │  │
│  │  /api/v1/... │    │    SQLite      │    │  callback +     │  │
│  └──────┬───────┘    └───────┬────────┘    │  retry/fail     │  │
│         │ publish            │ read         └─────────────────┘  │
│  ┌──────▼───────┐    ┌───────▼────────┐                         │
│  │   SSE Hub    │───▶│   Stream API   │                         │
│  └──────────────┘    └───────┬────────┘                         │
└──────────────────────────────┼──────────────────────────────────┘
                               │ SSE (text/event-stream)
                ┌──────────────▼───────────────┐
                │   Next.js BFF + Web UI       │
                │   Read Key / Write Key 留在服务端 │
                │   React Flow 画布              │
                └──────────────────────────────┘
```

核心取舍：

- **Agent 主动 push 事件**，平台不托管执行。Agent 的模型上下文、工具副作用、密钥都在对方手里，平台只负责记录和调度。
- **fork 用回调**。平台不可能知道 Agent 的内部状态；它把 checkpoint 和干预指令 POST 给 Agent 的 `resume_url`，由 Agent 自己恢复。
- **SSE 而不是 WebSocket**。单向推送足够，穿代理简单，前端用 `fetch` 就能消费。
- **浏览器不直连后端**。所有读请求、fork、示例运行都经 Next BFF，Key 只在服务端。

---

## 快速开始

需要 Go 1.26+（`go.mod` 为 `go 1.26.0`）、Node 20.9+（本机验证 24.18）、Python 3.10+。

### 1. 启动后端

本地开发至少要设置写入 Key；推荐同时设置读 Key 和回调密钥：

```powershell
cd backend
$env:TM_API_KEY="dev-key-change-me"
$env:TM_READ_KEY="dev-read-key-change-me"
$env:TM_CALLBACK_SECRET="dev-callback-secret-change-me"
$env:TM_ALLOW_PRIVATE_CALLBACKS="1"
go run .
```

bash：

```bash
cd backend
TM_API_KEY=dev-key-change-me \
TM_READ_KEY=dev-read-key-change-me \
TM_CALLBACK_SECRET=dev-callback-secret-change-me \
TM_ALLOW_PRIVATE_CALLBACKS=1 \
go run .
```

看到 `🚀 Time-Machine API on :8888` 即可。可选：

- `TM_ENCRYPTION_KEY=...`：开启事件/输入/checkpoint 等的 AES-256-GCM 静态加密；密钥丢失将无法读取旧数据。
- `TM_ALLOW_PRIVATE_CALLBACKS=1` 只为本地开发：允许回调 `localhost`。生产环境不要开。
- 数据默认写到 `backend/time-machine.db`，重启不丢。
- 更多配置见 `backend/.env.example`（Go 不会自动读 `.env`，需要 export 或写进启动脚本）。

健康检查：

```bash
curl http://localhost:8888/healthz
# {"status":"ok"}
```

### 2. 启动前端

```bash
cd frontend
npm install
cp .env.example .env.local
npm run dev
```

打开 <http://localhost:3100>。`.env.local` 至少包含：

```dotenv
NEXT_PUBLIC_TM_DEMO=1
TM_BACKEND_URL=http://localhost:8888
TM_API_KEY=dev-key-change-me
TM_READ_KEY=dev-read-key-change-me
```

- `TM_API_KEY` / `TM_READ_KEY` 仅服务端使用，不要加 `NEXT_PUBLIC_` 前缀。
- `TM_READ_KEY` 留空时读代理会退回使用 `TM_API_KEY`；后端未设置 `TM_READ_KEY` 时读接口公开。
- `NEXT_PUBLIC_TM_DEMO` 是构建时注入，修改后要重新 `npm run build`。

> 默认用 3100 而不是 3000：Windows 的 Hyper-V/WSL 可能把 3000 划进 TCP 排除端口段，导致 `EACCES`。需要 3000 时用 `npm run dev:3000`，并把后端 `TM_ALLOW_ORIGINS` 对应改成 3000。

### 3. 看一次示例运行

在网页上点 **运行示例 Agent**，BFF 用服务端写入 Key 调后端 demo 接口，创建 run 并跳转到工作台，画布实时长出 6 个节点。拖时间轴可以回放。

也可以用 curl（demo 路由需要写 Key）：

```bash
curl -s -X POST http://localhost:8888/api/v1/demo/runs \
  -H "Authorization: Bearer dev-key-change-me" \
  -H "Content-Type: application/json" \
  -d '{"query":"查一下服务器故障"}'
```

> 内置 demo 只演示可视化，不注册 `resume_url`，不能 fork。要体验真实 fork，请启动下面的参考 Agent。

---

## 接入一个 Agent

最小接入只需要三步：创建 run、上报事件、结束。

```bash
KEY=dev-key-change-me
READ_KEY=dev-read-key-change-me
API=http://localhost:8888

# 1. 创建 run（idempotency_key 可省略；建议带上以便安全重试）
RUN=$(curl -s -X POST "$API/api/v1/runs" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"agent_name":"my-agent","input":"查一下 CPU","idempotency_key":"my-first-run"}' \
  | python -c "import sys,json;print(json.load(sys.stdin)['id'])")

echo "RUN=$RUN"

# 2. 上报事件（1~100 条；client_event_id 用于幂等重试）
curl -s -X POST "$API/api/v1/runs/$RUN/events" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"events":[
    {"step_id":1,"node_name":"Input","event_type":"start","content":"收到任务","client_event_id":"evt-1"},
    {"step_id":2,"node_name":"LLM","event_type":"thought","content":"先看 CPU","client_event_id":"evt-2"},
    {"step_id":3,"node_name":"Tool","event_type":"action","content":"get_system_metrics()","client_event_id":"evt-3"}
  ]}'

# 3. 结束
curl -s -X POST "$API/api/v1/runs/$RUN/finish" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"status":"completed"}'
```

实时流（另开终端；设置 `TM_READ_KEY` 后需要读 Key）：

```bash
curl -N "$API/api/v1/runs/$RUN/stream?after_seq=0" \
  -H "Authorization: Bearer $READ_KEY"
```

浏览器打开 `http://localhost:3100/runs/<RUN>` 也能看到。

> 约定：`step_id` 必须随执行推进**单调不减**（跨批也不能倒退），平台返回 `400 step_out_of_order`。fork 按 `step_id < effective fork step` 复制历史，乱序会让 `parent_seq` 和恢复点错位。

---

## 支持定点重试（fork）

完整的平台/Agent 契约、字段和错误码见 [`docs/FORK_CONTRACT.md`](docs/FORK_CONTRACT.md)。要点：

1. 创建 run 时注册 `resume_url` 和 `resume_mode="resume"`（或 `"replay"`）；
2. 在每个可 fork 的步骤**执行之前**上报 checkpoint，并声明 `side_effects`；
3. Agent 实现 `POST /resume`：校验 HMAC 签名、快速返回 2xx、后台续跑、按子 run ID 去重；
4. 父 run 到达 `completed` / `failed` / `canceled` 后才能 fork。

带 resume 的 run：

```json
{
  "agent_name": "my-agent",
  "input": "查一下 CPU",
  "resume_url": "https://my-agent.example.com/resume",
  "resume_mode": "resume",
  "agent_version": "my-agent-1.2.0",
  "idempotency_key": "run-2026-001"
}
```

在第 3 步执行前存 checkpoint（step boundary 语义）：

```bash
curl -s -X POST "$API/api/v1/runs/$RUN/checkpoint" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "step_id":3,
    "state":{"messages":["..."],"next_step":3},
    "forkable":true,
    "side_effects":"idempotent",
    "agent_version":"my-agent-1.2.0",
    "schema_version":1
  }'
```

先查 fork 信息（实际恢复点、是否需要确认）：

```bash
curl -s "$API/api/v1/runs/$RUN/fork-info?from_step=3" \
  -H "Authorization: Bearer $READ_KEY"
```

再执行 fork：

```bash
curl -s -X POST "$API/api/v1/runs/$RUN/fork" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "from_step":3,
    "override":"改用只读命令，不要重启服务",
    "allow_side_effects":true,
    "idempotency_key":"fork-2026-001"
  }'
```

### 三种 resume_mode

| 模式 | 平台行为 | Agent 行为 | 适用 |
| --- | --- | --- | --- |
| `none` | 拒绝 fork（`409 resume_not_supported`） | 不需要实现回调 | 只想看轨迹 |
| `resume` | 取 `step_id <= N` 的最近 checkpoint `C`；复制 `step_id < C` 的历史事件；要求 `C` 存在且 `forkable=true` | 从 checkpoint 恢复，从 `C` 继续，重新执行 `C..N` | 推荐；真正的定点重试 |
| `replay` | 不恢复 checkpoint；复制 `step_id < N` 的历史事件 | 从父 run 录制事件重建前缀状态，从 `N` 继续；不重复上报前缀事件 | 没有 checkpoint，或副作用可重放 |

关键语义：

- **实际恢复点可能早于所选步骤**：`resume` 且最近 checkpoint 在 `C < N` 时，`fork_from_step=C`，`requested_from_step=N`。页面会明确显示实际落点。`fork_requested_step` 保留用户最初选的第 N 步。
- **没有 checkpoint 就拒绝**：`resume` 找不到 checkpoint 返回 `409 checkpoint_not_found`，绝不静默从第 1 步重跑。
- **副作用确认**：`resume` 所用 checkpoint 的 `side_effects=irreversible` 时必须带 `allow_side_effects=true`，否则 `409 side_effects_require_confirmation`；`replay` 会重新执行所选步骤及之后逻辑，**始终**要求该确认。`forkable=false` 的 checkpoint 不可用。平台不替 Agent 去重副作用，Agent 必须自己用幂等键/台账。
- **终态才能 fork**：父 run 仍在运行返回 `409 run_not_terminal`。
- **fork 幂等**：相同 `idempotency_key` 且父 run、`from_step`、`override` 相同时返回同一子 run（`200` + `Idempotent-Replay: true`）；用于不同请求返回 `409 idempotency_conflict`。
- **回调**：平台最多尝试 3 次；请求头包含 `X-TM-Timestamp`、`X-TM-Signature: sha256=...`、`X-TM-Idempotency-Key: <子 run_id>`。签名对 `<timestamp>.<原始 body>` 做 HMAC-SHA256，密钥为 `TM_CALLBACK_SECRET`（未设置时退回 `TM_API_KEY`）。
- **回调失败**：最终失败或 Agent 返回非 2xx（如签名校验 401）时，子 run 被标为 `failed` 并追加 `Platform / error` 事件。回调是重试幂等的：Agent 必须按子 `run_id` 去重。
- **覆盖指令**：`override` 原样交给 Agent；平台不解释其语义，也不能保证 Agent 真的改变了执行路径（参考 Agent 会据此改变第 6 步动作）。

回调载荷示例（详见契约）：

```json
{
  "event": "run.forked",
  "run_id": "run_child_xxx",
  "parent_run_id": "run_parent_yyy",
  "agent_version": "my-agent-1.2.0",
  "mode": "resume",
  "fork_from_step": 3,
  "requested_from_step": 3,
  "checkpoint_step": 3,
  "override": "改用只读命令，不要重启服务",
  "checkpoint": {"messages": ["..."], "next_step": 3},
  "checkpoint_meta": {
    "forkable": true,
    "side_effects": "idempotent",
    "agent_version": "my-agent-1.2.0",
    "schema_version": 1
  },
  "ingest_url": "https://tm.example.com/api/v1/runs/run_child_xxx/events",
  "stream_url": "https://tm.example.com/api/v1/runs/run_child_xxx/stream",
  "parent_events_url": "https://tm.example.com/api/v1/runs/run_parent_yyy/events"
}
```

---

## HTTP API

Base URL：`http://localhost:8888`

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/healthz` | 无 | 健康检查 |
| `POST` | `/api/v1/runs` | 写 Key | 创建运行（支持 `idempotency_key`；`kind=root/subagent`） |
| `GET` | `/api/v1/runs?limit=` | 读 Key* | 运行列表 |
| `GET` | `/api/v1/runs/{id}` | 读 Key* | 运行详情 |
| `POST` | `/api/v1/runs/{id}/events` | 写 Key | 批量上报事件（1~100 条） |
| `GET` | `/api/v1/runs/{id}/events?after_seq=` | 读 Key* | 拉历史事件 |
| `GET` | `/api/v1/runs/{id}/stream?after_seq=` | 读 Key* | SSE 实时流 |
| `GET` | `/api/v1/runs/{id}/fork-info?from_step=` | 读 Key* | 查询实际恢复点、副作用和是否可 fork |
| `POST` | `/api/v1/runs/{id}/checkpoint` | 写 Key | 保存 checkpoint（带 `forkable`/`side_effects`/版本） |
| `POST` | `/api/v1/runs/{id}/finish` | 写 Key | 结束运行（同状态幂等） |
| `POST` | `/api/v1/runs/{id}/fork` | 写 Key | 从某步分叉 |
| `POST` | `/api/v1/demo/runs` | 写 Key | 内置示例（`TM_DEMO=1` 时） |

\* 设置 `TM_READ_KEY` 后，读接口需要 `Authorization: Bearer <TM_READ_KEY>` 或写入 Key；未设置时公开。

写接口统一用：

```
Authorization: Bearer <TM_API_KEY>
```

错误格式：

```json
{
  "error": {
    "code": "side_effects_require_confirmation",
    "message": "the latest checkpoint declares irreversible side effects; retry with allow_side_effects=true after user confirmation"
  }
}
```

常见状态码：`400` 参数/步骤顺序错误、`401` Key 错误、`404` run 不存在、`409` 业务约束（终态、无 checkpoint、需要确认、幂等冲突等）、`413` 内容过大、`429` 限流、`500` 存储错误。

---

## 事件模型

一条 Event 的核心字段：

| 字段 | 说明 |
| --- | --- |
| `seq` | 服务端分配，运行内严格递增；排序、断线续传、画布 x 轴 |
| `step_id` | 业务步骤号，由 Agent 决定；checkpoint 和 fork 用它定位；必须单调不减 |
| `parent_seq` | 可选，图上的父事件；不填则链到上一条 |
| `node_name` | 节点名，例如 `LLM`、`Tool:search`、`Output` |
| `event_type` | `start` / `thought` / `action` / `observation` / `finish` / `error` / 自定义 |
| `content` | 人类可读内容（≤64KB），网页直接展示 |
| `payload` | 结构化数据（≤256KB），工具参数/结果/token 用量等 |
| `status` | `ok` / `error` |
| `client_event_id` | 可选幂等键（≤128 字节）；相同 run 内重复提交返回已存事件 |

约定：

- 批量大小 1..100；请求体 ≤ 2MB；`node_name` 和 `event_type` 必填。
- `event_type=finish` 会自动把运行中的 run 标为 `completed`；
- `error` 不会自动结束，Agent 可以恢复后继续；
- `observation` 通常用 `parent_seq` 指向同一步的 `action`；
- 同一个 `step_id` 可以有多条事件（action + observation）；
- run 结束后新事件返回 `409 run_finished`；已有 `client_event_id` 的事件重试仍返回原事件，方便确认最终写入。

画布布局：

- 事件按 `seq` 顺序进入 3 列蛇形网格（第 1 行从左到右、第 2 行从右到左，依次交替）；
- `parent_seq` 存在时连线到指定父节点，否则连到上一条事件；
- 只有错误边使用红色动画，其余连线保持静态；
- 节点选中用 2px 深色边框，不使用阴影或外发光。

---

## Python SDK

安装（Python 3.10+，零第三方依赖）：

```bash
cd sdks/python
pip install -e .
```

使用：

```python
from timemachine import Client, TimeMachineError, verify_callback

tm = Client("http://localhost:8888", "dev-key-change-me")

run = tm.start_run(
    "my-agent",
    "查一下服务器为什么变慢",
    resume_url="https://my-agent.example.com/resume",
    resume_mode="resume",
    agent_version="my-agent-1.2.0",
)

run.checkpoint(1, {"messages": [], "next_step": 1}, side_effects="none")

run.event("LLM", "thought", "先看 CPU 和内存", step_id=1, client_event_id="run-1:step-1:thought")
run.event("Tool", "action", "get_system_metrics()", step_id=2)
run.event("Tool", "observation", "cpu=99%, mem=61%", step_id=2)
run.event("Output", "finish", "CPU 过高，建议清理缓存", step_id=3)
run.finish("completed")
```

SDK 自动做这些事：

- `start_run` / `fork_run` / 事件会自动生成 `idempotency_key` / `client_event_id`（也可显式传入并复用以安全重试）；
- 对 429、5xx 和网络错误自动重试（默认 2 次，指数退避）；4xx 抛出带 `status` / `code` / `detail` 的 `TimeMachineError`；
- `verify_callback(secret, headers, body)` 校验回调的 `X-TM-Timestamp` / `X-TM-Signature`（300 秒时间窗、常量时间比较），必须传**原始请求体字节**。

查询 fork 信息与执行 fork：

```python
info = tm.get_fork_info(run.id, from_step=3)
# info["can_fork"] / info["fork_from_step"] / info["requires_confirmation"] / info["checkpoint"]

child = tm.fork_run(
    run.id,
    from_step=3,
    override="只告警，不要重启",
    allow_side_effects=info["requires_confirmation"],
)
```

`Run.step()` 是可选糖，自动发 action + observation/error：

```python
with run.step("Tool:search", step_id=2) as s:
    s["result"] = search(...)
```

参考 Agent 里 `/resume` 的校验示例：

```python
from fastapi import HTTPException, Request

@app.post("/resume")
async def resume(request: Request):
    raw = await request.body()
    try:
        verify_callback(CALLBACK_SECRET, request.headers, raw)
    except CallbackVerificationError as exc:
        raise HTTPException(status_code=401, detail=str(exc)) from exc
    body = json.loads(raw)
    # 先按 body["run_id"] 去重，再快速返回 2xx，后台执行
    ...
```

---

## 参考 Agent

`examples/resumable_agent` 是一个 8 步 FastAPI 参考 Agent，覆盖真实的 checkpoint/resume/replay 流程：

1. 接收并制定计划  
2. 拉取日志  
3. 拉取指标  
4. 诊断根因  
5. 决定处置动作  
6. 执行外部动作（重启服务或仅告警；幂等副作用台账）  
7. 验证恢复  
8. 汇总结论并结束  

启动：

```bash
# 1. 安装 SDK
cd sdks/python && pip install -e .

# 2. 安装示例依赖
cd ../../examples/resumable_agent
pip install -r requirements.txt

# 3. 启动（平台需要在 8888 运行）
$env:TM_BASE="http://localhost:8888"
$env:TM_API_KEY="dev-key-change-me"
$env:TM_CALLBACK_SECRET="dev-callback-secret-change-me"
$env:PUBLIC_URL="http://localhost:9000"
python main.py
```

发起运行：

```bash
curl -s -X POST http://localhost:9000/run \
  -H "Content-Type: application/json" \
  -d '{"query":"结账服务在高峰期返回 502，请排查并给出处置建议"}'
```

打开返回的 `run_id` 对应页面 `http://localhost:3100/runs/<run_id>`。在网页上：

1. 事件实时出现；
2. 点第 6 步（处置动作之前）的节点，把 override 改成“只告警，不要重启”；
3. 勾选副作用确认，点 **从此刻分叉重跑**；
4. 平台创建子 run 并回调参考 Agent；子 run 先显示第 6 步之前的前缀事件，然后实时长出新的第 6、7、8 步；
5. 侧栏显示父 run 在分叉点的原内容和本次干预；
6. 在子 run 的轨迹里可以看到动作从 `restart_service` 变成 `notify_only`（只在 override 命中“只告警/不要重启/alert-only”等指令时）。

可选演示：

```json
{"query":"查一下结账服务为什么 502","fail_step":4,"resume_mode":"resume"}
```

会在第 4 步抛错，run 进入 `failed`。之后可在 UI 选择第 4 步分叉，从 checkpoint 恢复并成功完成。

```json
{"query":"重复告警演练","resume_mode":"replay"}
```

会创建一个 replay run；对它 fork 时平台不恢复 checkpoint，而是复制第 3 步之前的前缀、要求确认副作用，并要求 Agent 通过 `parent_events_url` 重建前缀状态后从第 3 步继续执行。

前提：后端启动时带了 `TM_ALLOW_PRIVATE_CALLBACKS=1`，否则创建带 `resume_url` 的 run 会返回 `resume_url_not_allowed`。参考 Agent 的环境变量：`TM_BASE`、`TM_API_KEY`、`TM_CALLBACK_SECRET`（未设置时退回 API Key）、`PUBLIC_URL`、`AGENT_VERSION`、`DEMO_STATE_DIR`（默认 `examples/resumable_agent/state`，副作用台账为 `side_effects.jsonl`）、`PORT`。

> 参考 Agent 的 callback 去重集合和任务运行在进程内存中；生产 Agent 应把去重键和幂等副作用台账落盘。

---

## 环境变量

### 后端

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `TM_ADDR` | `:8888` | 监听地址 |
| `TM_DB` | `time-machine.db` | SQLite 路径 |
| `TM_API_KEY` | `dev-key-change-me` | 写入接口 Key，生产务必更换 |
| `TM_READ_KEY` | 空 | 读接口 Key；设置后读接口需要 Read Key 或写入 Key；留空则公开 |
| `TM_CALLBACK_SECRET` | 空 | fork 回调 HMAC 密钥；留空退回 `TM_API_KEY` |
| `TM_ENCRYPTION_KEY` | 空 | 可选静态加密密钥（AES-256-GCM）；设置后新写入的 `input`、`metadata`、`override`、事件 `content`/`payload`、checkpoint `state` 加密存储 |
| `TM_PUBLIC_URL` | `http://localhost:8888` | 平台对外地址，用于拼接回调里的 ingest/stream/parent_events URL |
| `TM_ALLOW_ORIGINS` | 3100/3000 本地四个源 | CORS 白名单，逗号分隔 |
| `TM_DEMO` | `1` | 是否开启内置示例；生产设 `0` |
| `TM_ALLOW_PRIVATE_CALLBACKS` | `0` | 是否允许回调 localhost/私网；仅本地开发 |
| `TM_CALLBACK_ALLOW_HOSTS` | 空 | 回调域名白名单，逗号分隔；设置后优先于私网检查 |

### 前端

| 变量 | 说明 |
| --- | --- |
| `TM_BACKEND_URL` | Next 服务端（BFF）访问后端 |
| `TM_API_KEY` | 仅服务端使用（写操作 / demo / 兜底读）；不要加 `NEXT_PUBLIC_` |
| `TM_READ_KEY` | 仅服务端使用（读代理）；留空退回 `TM_API_KEY` |
| `NEXT_PUBLIC_TM_DEMO` | 是否显示“运行示例 Agent”；构建时注入 |

---

## 项目结构

```text
.
├── backend/
│   ├── main.go
│   ├── go.mod
│   ├── .env.example
│   └── internal/
│       ├── api/          # 路由、handlers、SSE、fork、回调签名/重试、限流
│       │   └── api_test.go
│       ├── config/       # 环境变量
│       ├── hub/          # SSE 发布订阅
│       ├── model/        # Run / Event / Checkpoint / 状态常量
│       └── store/        # SQLite 存储、fork 事务、加密、清理
│           ├── crypt.go
│           ├── store.go
│           ├── sqlite.go
│           └── store_test.go
├── frontend/
│   ├── app/
│   │   ├── page.tsx                  # 运行列表
│   │   ├── runs/[id]/page.tsx        # Suspense 外壳
│   │   ├── runs/[id]/workspace.tsx   # 工作台（画布/时间轴/fork 确认）
│   │   ├── api/proxy/[...path]/      # 同源读代理（Read Key 隐藏）
│   │   ├── api/demo/runs/            # 示例运行写代理
│   │   └── api/runs/[id]/fork/       # fork 写代理（服务端注入 Key）
│   ├── components/
│   │   ├── TraceGraph.tsx
│   │   └── StatusText.tsx
│   └── lib/
│       ├── api.ts
│       ├── server-backend.ts
│       └── types.ts
├── sdks/python/
│   ├── pyproject.toml
│   ├── timemachine/__init__.py
│   └── tests/test_timemachine.py
├── examples/resumable_agent/
│   ├── main.py
│   └── requirements.txt
├── scripts/verify_e2e.py
├── scripts/ui_smoke.py
├── docs/
│   ├── FORK_CONTRACT.md
│   ├── E2E_EVIDENCE.md
│   ├── UI_EVIDENCE.md
│   ├── UI_DESIGN_RULES.md
│   ├── ACCEPTANCE.md
│   └── images/
└── README.md
```

---

## 开发与验收

后端：

```bash
cd backend
gofmt -l .
go test ./...
go vet ./...
```

Python SDK：

```bash
cd sdks/python
python -m unittest discover -s tests -v
```

前端：

```bash
cd frontend
npm run lint
npm run build
```

端到端验收（真实启动 Go 后端、FastAPI 参考 Agent 和 Next 服务；先构建前端）：

```bash
python scripts/verify_e2e.py
```

脚本会在随机空闲端口起服务，覆盖 40 项检查：读接口鉴权、BFF 读写代理、SSE、8 步参考 Agent、checkpoint/resume/replay、fork 幂等、副作用确认、回调签名、静态加密落库等；运行结果写入 [`docs/E2E_EVIDENCE.md`](docs/E2E_EVIDENCE.md)。更完整的验收说明、证据和已知边界见 [`docs/ACCEPTANCE.md`](docs/ACCEPTANCE.md)。

浏览器 UI 冒烟（使用 Playwright 驱动本机 Edge；首次执行前安装 `python -m pip install playwright`）：

```bash
python scripts/ui_smoke.py
```

脚本会验证首页列表、恢复点提示、副作用确认、fork 跳转、override 生效、Replay 警告，以及七条界面设计法则的自动抽查（无 Emoji、无阴影/渐变/模糊/动画、状态无胶囊、无技术栈/API 泄露、无营销文案等），共 39 项；结果与截图写入 [`docs/UI_EVIDENCE.md`](docs/UI_EVIDENCE.md)，设计约束的实现对应见 [`docs/UI_DESIGN_RULES.md`](docs/UI_DESIGN_RULES.md)。该脚本不含像素级视觉回归和多浏览器兼容性覆盖。

本地联调建议开三个终端：

```bash
# 1. 平台
cd backend && TM_API_KEY=dev-key-change-me TM_READ_KEY=dev-read-key-change-me TM_CALLBACK_SECRET=dev-callback-secret-change-me TM_ALLOW_PRIVATE_CALLBACKS=1 go run .

# 2. 参考 Agent
cd examples/resumable_agent
TM_API_KEY=dev-key-change-me TM_CALLBACK_SECRET=dev-callback-secret-change-me PUBLIC_URL=http://localhost:9000 python main.py

# 3. 前端
cd frontend && npm run dev
```

---

## 安全与已知边界

当前仍是**单租户**应用，但已经落地：

- 写入接口 API Key、读接口可选 Read Key，常量时间比较；
- 前端 BFF 代理读写/fork/SSE，写 Key 和读 Key 不进入浏览器；
- fork 回调 HMAC-SHA256 签名（时间戳 + 原始请求体）与 `X-TM-Idempotency-Key`；失败重试 3 次；
- 副作用确认、checkpoint 可 fork 标记、agent/schema 版本元数据；
- 事件/创建/fork/finish 幂等（`client_event_id`、`idempotency_key`、终态 finish）；
- 可选 AES-256-GCM 静态加密（`TM_ENCRYPTION_KEY`）；旧明文行可读但不会自动重写；
- 按来源 IP 限流（20 req/s，burst 40）、请求体/字段大小限制；
- 回调 URL 协议校验、私网/loopback 拦截、域名白名单、不跟随重定向、15 秒超时；
- 无事件僵尸 run 在 30 分钟后自动标 failed；默认保留 30 天，过期 run 级联删除；
- 读接口和 SSE 的 BFF 路径白名单（只放行 runs 读取）。

上线前仍需要处理或知悉：

- **没有用户登录/项目隔离**：所有 Key 是共享的；能访问网页的人就能触发 fork 和 demo（使用服务端 Key）。公网部署前要加登录/会话、项目/租户隔离和每用户权限。
- **回调失败是“至多 3 次”的尽力而为**：如果 Agent 已受理但 2xx 响应丢失，平台仍可能把子 run 标为 `failed`；目前没有自动对账/重开机制，晚到的新事件会被 `run_finished` 拒绝。生产 Agent 应把回调受理状态和副作用台账落盘。
- **父 run 必须终态才能 fork**：不支持对运行中的 run 做快照分叉。
- **SQLite 单写者 + 进程内 SSE Hub**：适合单实例；多实例部署前换 Postgres/消息总线。
- **静态加密是环境级单密钥，没有轮换/按租户密钥**；开启前已写入的明文行保持明文。
- **版本一致性由 Agent 负责**：平台只保存/回传 `agent_version` 和 `schema_version`，不会在 fork 前强制拒绝不兼容版本。
- **UI 自动化只覆盖冒烟**：`scripts/ui_smoke.py` 用 Playwright + Edge 覆盖 39 项交互与设计约束抽查；没有像素级视觉回归、Firefox/Safari 或移动端覆盖。
- **Next standalone 配置提示**：构建使用 `output: standalone`，但本地 E2E 仍用 `next start`（会打印警告且功能可用）；生产部署应使用 `node .next/standalone/server.js` 并按 Next 文档复制 `.next/static` 与 `public`。
- **不要往 `payload` 里塞密钥/用户隐私**：即使开启静态加密，展示页和 BFF 仍会原样返回给有权限的查看者。
- **Agent 参考实现的限制**：去重集合和任务运行在进程内存中，重启后需依赖平台终态检查；生产使用应持久化。

已有防护清单见 `backend/internal/api/api_test.go`、`backend/internal/store/store_test.go`、`sdks/python/tests/test_timemachine.py`、`scripts/verify_e2e.py` 和 `scripts/ui_smoke.py`。

---

## License

私有项目，按你的实际需要补充 License。
