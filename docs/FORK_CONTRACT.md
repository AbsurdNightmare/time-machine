# Fork 契约（v1）

本文是平台与 Agent 之间关于 checkpoint、事件、fork 回调的正式约定。页面上的
“从第 N 步重做”是产品语义，真正执行时以本文为准：**fork 的目标是创建一个可审计、
可重试、不会静默从头重跑的子 run。**

## 1. 术语

- **step boundary**：`step_id = N` 表示“即将执行第 N 步之前”的边界。
- **checkpoint(step=N)**：Agent 在执行第 N 步之前保存的状态快照。它是恢复点，不是第 N 步执行后的结果。
- **fork from_step=N**：请求从第 N 步重新开始执行；实际恢复点可能早于 N，见下文。
- **resume fork**：依赖 checkpoint 的恢复，平台只复制 checkpoint 之前的历史。
- **replay fork**：不依赖 checkpoint，Agent 需要根据父 run 的录制事件重建前缀状态，再从第 N 步执行。
- **effective fork step**：平台真正开始复制/执行的位置。resume 时它等于所用 checkpoint 的 step，replay 时等于请求的 `from_step`。

## 2. resume_mode

创建 run 时由 Agent 通过 `resume_mode` 声明：

| 值 | 含义 | 是否允许 fork |
| --- | --- | --- |
| `none` | 不提供恢复能力（默认） | 否，`409 resume_not_supported` |
| `resume` | Agent 实现了 `/resume` 回调，并在步骤前写 checkpoint | 是，必须有可用 checkpoint |
| `replay` | Agent 实现了 `/resume` 回调，可根据录制前缀重放 | 是，不需要 checkpoint |

`resume_mode` 不是 `none` 时，必须提供绝对 `http(s)` URL 的 `resume_url`，且通过回调地址策略校验。

## 3. 选点、复制与恢复

请求 `from_step=N` 时：

1. 父 run 必须存在。
2. 父 run 必须已经处于终态 `completed`、`failed` 或 `canceled`；否则 `409 run_not_terminal`。
3. 父 run 必须至少有一条 `step_id = N` 的事件；否则 `400 step_not_found`。
4. `resume` 模式：
   - 取 `step_id <= N` 中最近的一个 checkpoint，记为 `C`。没有则 `409 checkpoint_not_found`，**绝不回退到第 1 步**。
   - checkpoint 的 `forkable=false` 时 `409 checkpoint_not_forkable`。
   - checkpoint 的 `side_effects=irreversible` 时，必须由调用方显式传入 `allow_side_effects=true`，否则 `409 side_effects_require_confirmation`。
   - 平台复制父 run 中 `step_id < C` 的事件；`C..N`（含 N）会由 Agent 重新执行，即使所选 N 大于 C。
   - 回调中的 `fork_from_step = C`、`checkpoint_step = C`、`requested_from_step = N`；子 run 的 `fork_requested_step = N`、`fork_from_step = C`、`checkpoint_step = C`。
5. `replay` 模式：
   - 不使用 checkpoint，effective fork step 就是 N。
   - 平台复制父 run 中 `step_id < N` 的事件。
   - 调用的 `allow_side_effects` 必须为 true，否则 `409 side_effects_require_confirmation`。平台无法判断 replay 会执行什么外部动作，因此始终要求显式确认。
   - 回调中的 `fork_from_step = N`、`requested_from_step = N`、`replay_from_step = N`，不带 `checkpoint`。
6. 子 run 继承父 run 的 `agent_name`、`title`（追加 ` · fork`）、`input`、`metadata`、`resume_url`、`resume_mode`、`agent_version`，以及本次 `override`。

`override` 是给 Agent 的人类干预文本，平台不解释其内容，也不能替 Agent 判断它是否真的产生了效果。

## 4. Agent 必须遵守

1. 创建 run 时传入 `resume_url`、`resume_mode`，建议同时传 `agent_version`。
2. 在每个可 fork 的步骤**执行之前**写 checkpoint，并准确声明 checkpoint 元数据。
3. 保证 `step_id` 单调不减（批内和跨批都不能倒退）；平台会拒绝 `400 step_out_of_order`。
4. 为事件提供稳定的 `client_event_id`。相同 run 内相同 ID 的重试会返回已保存的事件，不重复入库。
5. `/resume` 必须：
   - 用**原始请求体字节**校验 `X-TM-Timestamp` / `X-TM-Signature`（见第 6 节），失败返回 401；
   - 快速返回 2xx，把实际执行放到后台；
   - 以子 `run_id` 做回调去重；同一 `run_id` 的重复回调不能重复执行；
   - resume：从 `checkpoint` 恢复，按 `checkpoint_meta.agent_version` / `schema_version` 判断自己是否能安全恢复；
   - replay：通过 `parent_events_url` 或自己的记录重建 `step < fork_from_step` 的状态，**不要再次上报这些前缀事件**；
   - 只从 `fork_from_step`（resume 是 checkpoint 步，replay 是请求步）开始上报新事件。
6. `finish` 事件会把 run 自动置为 `completed`；Agent 随后再调 `/finish` 是幂等的。
7. 平台只保证事件/checkpoint 的记录与 fork 调度，不保证外部副作用只发生一次。Agent 必须自己用幂等键、事务或操作台账处理重复执行；尤其要理解 `allow_side_effects=true` 不代表平台会替 Agent 去重。

## 5. HTTP 合同

### 5.1 查询 fork 信息

`GET /api/v1/runs/{id}/fork-info?from_step=N`（读鉴权：设置了 `TM_READ_KEY` 时需要 Read Key 或 API Key）

响应：`200`，字段：

```json
{
  "run_id": "run_...",
  "mode": "resume",
  "requested_from_step": 8,
  "fork_from_step": 6,
  "checkpoint": {
    "step_id": 6,
    "forkable": true,
    "side_effects": "irreversible",
    "agent_version": "my-agent-1.2.0",
    "schema_version": 1,
    "created_at": 1797512582478
  },
  "can_fork": true,
  "requires_confirmation": true,
  "reason": "side_effects_require_confirmation",
  "message": "..."
}
```

- `can_fork=false` 时 `reason` 可能是 `resume_not_supported`、`run_not_terminal`、`callback_not_allowed`、`step_not_found`、`checkpoint_not_found`、`checkpoint_not_forkable`。
- `can_fork=true` 且 `requires_confirmation=true` 时，调用 fork 必须带 `allow_side_effects=true`。
- replay 的响应中 `checkpoint` 省略，且始终 `requires_confirmation=true`。
- 该接口不会返回 `checkpoint.state`（状态快照只在回调里给 Agent）或父 run 的 `resume_url`。

### 5.2 执行 fork

`POST /api/v1/runs/{id}/fork`（写鉴权）

```json
{
  "from_step": 8,
  "override": "只告警，不要重启",
  "allow_side_effects": true,
  "idempotency_key": "optional-retry-key"
}
```

- `from_step` 必填且 > 0；`override <= 32KB`；`idempotency_key <= 128` 字节。
- 成功返回 `201` 和子 run。若提供了 `idempotency_key`，且同一个 key 已经用于“同一父 run、同一 from_step、同一 override”，返回 `200` 已存在的子 run，并带响应头 `Idempotent-Replay: true`；同一个 key 被不同请求使用时返回 `409 idempotency_conflict`。相同的 parent/from_step/override 但不同 `allow_side_effects` 重试也会复用已创建的子 run（确认语义以第一次成功创建为准）。
- 平台在写事务完成后立刻返回；调用 Agent 是异步的。

错误码（`400` 参数、`404` run 不存在、`409` 业务约束）：

| code | 触发条件 |
| --- | --- |
| `invalid_json` / `invalid_from_step` | 请求体非法 / `from_step <= 0` |
| `override_too_large` / `invalid_idempotency_key` | 大小限制 |
| `run_not_found` | 父 run 不存在 |
| `step_not_found` | 父 run 没有 `step_id=N` 的事件 |
| `resume_not_supported` | run 没有注册 `resume_url` 或 `resume_mode=none` |
| `run_not_terminal` | 父 run 仍在运行 |
| `callback_not_allowed` | 当前回调策略不允许父 run 的 `resume_url` |
| `checkpoint_not_found` | resume 模式没有 `step_id <= N` 的 checkpoint |
| `checkpoint_not_forkable` | 该 checkpoint 标记为 `forkable=false` |
| `side_effects_require_confirmation` | 需确认不可逆副作用，或 replay 未确认 |
| `idempotency_conflict` | 幂等键被不同的 fork 请求使用 |

### 5.3 Checkpoint

`POST /api/v1/runs/{id}/checkpoint`（写鉴权）

```json
{
  "step_id": 6,
  "state": {"messages": [], "next_step": 6},
  "forkable": true,
  "side_effects": "irreversible",
  "agent_version": "my-agent-1.2.0",
  "schema_version": 1
}
```

- `step_id > 0` 且 `state` 非空；运行结束后不再接受 checkpoint（`409 run_finished`）。
- `forkable` 默认 `true`；`side_effects` 默认 `none`，只能是 `none` / `idempotent` / `irreversible`。
- `agent_version` 默认取 run 的 `agent_version`；`schema_version` 默认 `1`。Agent 可以声明更高的版本，平台原样保存并回传给 Agent。
- 同一 run 同一个 `step_id` 重复写 checkpoint 会覆盖旧快照（以最后写入为准）。

### 5.4 事件与终态

- `POST /api/v1/runs/{id}/events` 批量 1..100 条，请求体 <= 2MB，`content <= 64KB`、`payload <= 256KB`。
- `seq` 由平台分配；客户端传的 `id`、`seq`、`run_id` 被忽略。
- `step_id` 在一个 run 内必须单调不减；违反返回 `400 step_out_of_order`。
- `client_event_id` 在一个 run 内唯一。重复提交同一个 `client_event_id` 会返回已保存的那条事件，不会重复入库；这项重试在 run 结束后仍然允许。
- 终态 run 的新事件返回 `409 run_finished`；`finish` 事件会自动把运行中的 run 置为 `completed`。
- `POST /api/v1/runs/{id}/finish` 默认 `status=completed`，也允许 `failed`、`canceled`；同状态重复调用返回 `200` 和 `idempotent: true`，不同状态返回 `409 run_finished`。

## 6. 回调合同

平台对子 run 的 `resume_url` 发起 `POST`：

```json
{
  "event": "run.forked",
  "run_id": "run_child",
  "parent_run_id": "run_parent",
  "agent_version": "my-agent-1.2.0",
  "mode": "resume",
  "fork_from_step": 6,
  "requested_from_step": 8,
  "checkpoint_step": 6,
  "override": "只告警，不要重启",
  "checkpoint": {"messages": [], "next_step": 6},
  "checkpoint_meta": {
    "forkable": true,
    "side_effects": "irreversible",
    "agent_version": "my-agent-1.2.0",
    "schema_version": 1
  },
  "ingest_url": "https://tm.example.com/api/v1/runs/run_child/events",
  "stream_url": "https://tm.example.com/api/v1/runs/run_child/stream",
  "parent_events_url": "https://tm.example.com/api/v1/runs/run_parent/events"
}
```

- `mode=replay` 时没有 `checkpoint_step`、`checkpoint`、`checkpoint_meta`，带 `replay_from_step = fork_from_step`；`mode=resume` 时不带 `replay_from_step`（Go 字段带 `omitempty`）。
- 请求头：
  - `Content-Type: application/json`
  - `X-TM-Event: run.forked`
  - `X-TM-Idempotency-Key: <child run_id>`（重试时保持不变）
  - `X-TM-Timestamp: <Unix 秒>`
  - `X-TM-Signature: sha256=<hex>`
  - `User-Agent: time-machine/0.2`
- 签名算法：

```text
message = "<X-TM-Timestamp>." + <原始请求体字节>
signature = "sha256=" + hex(HMAC-SHA256(TM_CALLBACK_SECRET_OR_API_KEY, message))
```

  推荐用 Python SDK 的 `verify_callback(secret, headers, body)`（校验时间窗 300 秒且使用常量时间比较）。必须用原始请求体，不能反序列化后重新编码。
- 回调密钥：`TM_CALLBACK_SECRET`；未设置时平台退回 `TM_API_KEY`，Agent 必须使用同一个值。
- 2xx 即受理；平台最多尝试 3 次（网络错误、408、425、429、5xx 才重试，退避 0.5s、1s）；其它 4xx 不重试。最终失败时子 run 被标为 `failed` 并追加 `Platform / error` 事件。
- 已知局限：若 Agent 已经受理但 2xx 响应丢失，平台重试后仍可能失败并把子 run 标为终态；Agent 必须以 `run_id` 去重并避免在回调里同步执行副作用。

## 7. 读取与鉴权

- 设置 `TM_READ_KEY` 后，`GET /api/v1/runs*`、详情、事件、SSE、fork-info 需要 `Authorization: Bearer <TM_READ_KEY>` 或写入 Key；留空时读接口公开（仅本地开发）。
- 写接口始终需要 `Authorization: Bearer <TM_API_KEY>`；demo 路由也使用写 Key。
- Web 前端通过同源 BFF 读取；浏览器拿不到 `TM_READ_KEY` / `TM_API_KEY`。

## 8. 版本与兼容

平台保存并原样回传 `agent_version` 和 checkpoint `schema_version`，但**不会**在 fork 时强制比较或拒绝版本不一致；由 Agent 在 `/resume` 中判断自己是否能恢复。若 Agent 需要拒绝，应返回 4xx，平台会将子 run 标为失败并显示失败原因。

## 9. 最小验收清单

- [ ] 父 run 结束前 fork 返回 `run_not_terminal`
- [ ] resume 没有 checkpoint 返回 `checkpoint_not_found`，不静默重跑
- [ ] fork-info 暴露实际 `fork_from_step`，而不是只回显请求步数
- [ ] `side_effects=irreversible` 或 replay 必须显式确认
- [ ] 相同幂等键重试返回同一个子 run
- [ ] 回调签名失败时 Agent 返回 401，平台子 run 失败
- [ ] 子 run 只含 `step_id < effective fork step` 的前缀事件
- [ ] replay 子 run 从请求步骤继续，前缀由 Agent 重建，不重复上报
- [ ] 事件重试不重复入库，终态后的新事件被拒绝
