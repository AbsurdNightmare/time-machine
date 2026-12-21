# E2E 验收记录

- 生成时间：2026-12-17T21:21:40+08:00
- 执行命令：`python scripts/verify_e2e.py`
- 环境：win32 / Python 3.11.9
- 临时数据库：`.e2e/verify.db`（`TM_ENCRYPTION_KEY` 已开启）
- 结果：**全部通过**（40/40 项通过）

## 检查项

| 检查 | 结果 | 说明 |
| --- | --- | --- |
| 读接口拒绝匿名访问 | PASS | HTTP 401 |
| 读接口接受 Read Key | PASS | HTTP 200 |
| BFF 用服务端 Read Key 代理列表 | PASS | HTTP 200 |
| BFF 只放行白名单读路径 | PASS | HTTP 404 |
| 前端页面可访问 | PASS | HTTP 200 |
| BFF 启动内置 demo | PASS | HTTP 202 |
| demo 通过 BFF 订阅并完成 | PASS | completed |
| BFF 代理事件读取 | PASS | HTTP 200 |
| 参考 Agent 创建 run | PASS | HTTP 200 b'{"run_id":"run_661c09585184fb14e5756676","incident_id":"INC-E2E-7CDAED4F","agent_version":"tm-reference-agent-2.0.0","resume_mode":"resume"}' |
| 参考 Agent 成功完成 8 步 | PASS | completed |
| 父 run 事件覆盖 step 1..8 且单调 | PASS | steps=[1, 2, 3, 4, 5, 6, 7, 8] |
| 父 run 有 finish 事件 | PASS | 1 |
| 事件 content 静态加密 | PASS | enc:v1:KTb9dKoIkCkzW |
| checkpoint state 静态加密 | PASS | enc:v1:3zjOU/GsQ1QMK |
| fork-info 暴露实际恢复点与不可逆副作用 | PASS | {"run_id": "run_661c09585184fb14e5756676", "mode": "resume", "requested_from_step": 6, "fork_from_step": 6, "checkpoint": {"step_id": 6, "forkable": true, "side_effects": "irreversible", "agent_version": "tm-reference-ag |
| 未确认不可逆副作用时拒绝 fork | PASS | status=409 code=side_effects_require_confirmation |
| fork 幂等键重试返回同一子 run | PASS | run_94a5b9b5f24435a061a9e786 |
| resume 子 run 落点正确 | PASS | {"fork_from_step": 6, "fork_requested_step": 6, "checkpoint_step": 6, "status": "completed"} |
| resume 只复制 checkpoint 之前的前缀 | PASS | copied=7 expected=7 |
| 子 run 收到用户覆盖指令 | PASS | 人工干预: 只告警，不要重启 |
| override 改变了子 run 的处置动作 | PASS | notify_only |
| 子 run 事件 seq 无重复且 step 单调 | PASS | 12 events |
| 子 run 有 finish 事件 | PASS |  |
| BFF 代理 fork-info | PASS | HTTP 200 {'run_id': 'run_661c09585184fb14e5756676', 'mode': 'resume', 'requested_from_step': 8, 'fork_from_step': 8, 'checkpoint': {'step_id': 8, 'forkable': True, 'side_effects': 'none', 'agent_version': 'tm- |
| BFF 代理 fork | PASS | HTTP 201 b'{"id":"run_d565e03e6b607f764db6858e","parent_run_id":"run_661c09585184fb14e5756676","kind":"fork","agent_version":"tm-reference-agent-2.0.0","fork_from_step":8,"fork_requested_step":8,"checkpoint_step' |
| BFF 透传幂等重放头 | PASS | HTTP 200 header='true' |
| BFF 创建的 fork 子 run 完成 | PASS | completed |
| 参考 Agent 创建故障注入 run | PASS | HTTP 200 |
| 故障注入 run 失败 | PASS | failed |
| 失败 run 有 error 事件 | PASS |  |
| 失败 run 也可查询 fork-info | PASS | {"run_id": "run_8d64c68223e298d8ce66d2ef", "mode": "resume", "requested_from_step": 4, "fork_from_step": 4, "checkpoint": {"step_id": 4, "forkable": true, "side_effects": "irreversible", "agent_versio |
| 失败 run 从 checkpoint 恢复成功 | PASS | {"status": "completed", "fork_from_step": 4, "checkpoint_step": 4} |
| 参考 Agent 创建 replay run | PASS | HTTP 200 |
| replay 父 run 完成 | PASS | completed |
| replay fork-info 无 checkpoint 但要求确认副作用 | PASS | {"run_id": "run_c2537f1172e656ce16d379a5", "mode": "replay", "requested_from_step": 3, "fork_from_step": 3, "can_fork": true, "reason": "side_effects_require_confirmation", "message": "replay re-execu |
| replay 未确认副作用时拒绝 fork | PASS | HTTP 409 code=side_effects_require_confirmation |
| replay 子 run 从第 3 步继续且无 checkpoint | PASS | {"status": "completed", "checkpoint_step": null, "fork_from_step": 3, "resume_mode": "replay"} |
| replay 复制 step<3 前缀、之后由 Agent 重建并执行 | PASS | prefix=3 steps=[1, 2, 3, 4, 5, 6, 7, 8] action=notify_only |
| Agent 拒绝无签名回调 | PASS | HTTP 401 |
| BFF 代理 SSE 历史 + done | PASS | HTTP 200, bytes=6038 |

## 本次测试数据

- `demo_run_id`: `run_b59fe5ab84079a5c41b689db`
- `resume_parent_id`: `run_661c09585184fb14e5756676`
- `resume_child_id`: `run_94a5b9b5f24435a061a9e786`
- `bff_child_id`: `run_d565e03e6b607f764db6858e`
- `failed_parent_id`: `run_8d64c68223e298d8ce66d2ef`
- `recovered_child_id`: `run_1448aeb8af48ead44ba1020f`
- `replay_parent_id`: `run_c2537f1172e656ce16d379a5`
- `replay_child_id`: `run_11846ad0b736ddb1cec861b8`
- `parent_event_count`: `11`
- `child_event_count`: `12`

## 覆盖到的路径

- FastAPI 参考 Agent：8 步真实流程、checkpoint、HMAC 回调、幂等事件/动作、失败注入、从失败点恢复、replay 状态重建。
- Go 平台：读接口鉴权、原语写入、fork-info、副作用确认、fork 幂等、回调重试（Go 单测覆盖）、静态加密落库。
- Next BFF：读代理、写代理、fork 代理、幂等头透传、SSE 代理、内置 demo。
- 本脚本不启动浏览器，因此未覆盖点击交互与视觉布局；这部分由 `npm run lint` / `npm run build` 与人工浏览器检查覆盖。
