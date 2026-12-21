from __future__ import annotations

import asyncio
import hashlib
import json
import os
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

import uvicorn
from fastapi import FastAPI, HTTPException, Request

from timemachine import (
    CallbackVerificationError,
    Client,
    Run,
    TimeMachineError,
    verify_callback,
)

TM_BASE = os.environ.get("TM_BASE", "http://localhost:8888")
TM_KEY = os.environ["TM_API_KEY"]
PUBLIC_URL = os.environ.get("PUBLIC_URL", "http://localhost:9000").rstrip("/")
# 平台和 Agent 必须共享同一个回调密钥；本地开发默认退回 API Key。
CALLBACK_SECRET = os.environ.get("TM_CALLBACK_SECRET") or TM_KEY
AGENT_VERSION = os.environ.get("AGENT_VERSION", "tm-reference-agent-2.0.0")
SCHEMA_VERSION = 1
MAX_STEP = 8
ACTION_STEP = 6

STATE_DIR = Path(
    os.environ.get("DEMO_STATE_DIR", str(Path(__file__).resolve().parent / "state"))
)
STATE_DIR.mkdir(parents=True, exist_ok=True)
LEDGER_PATH = STATE_DIR / "side_effects.jsonl"

tm = Client(TM_BASE, TM_KEY)
app = FastAPI(title="time-machine reference resumable agent")

_ACTIVE: set[str] = set()
_DONE: set[str] = set()
_TASKS: set[asyncio.Task] = set()


def spawn(coro) -> None:
    """持有任务引用，避免 create_task 的返回值被 GC。"""
    task = asyncio.create_task(coro)
    _TASKS.add(task)
    task.add_done_callback(_TASKS.discard)


def utc_now() -> str:
    return datetime.now(timezone.utc).isoformat(timespec="seconds")


def incident_id_for(query: str) -> str:
    return "INC-" + hashlib.sha1(query.encode("utf-8")).hexdigest()[:8].upper()


def fetch_logs(incident_id: str) -> list[str]:
    return [
        f"{incident_id} 20:01:12 checkout-api ERROR upstream db timeout: context deadline exceeded",
        f"{incident_id} 20:01:19 checkout-api ERROR upstream db timeout: context deadline exceeded",
        f"{incident_id} 20:01:22 checkout-api WARN db pool active=100/100 wait=1.31s",
        f"{incident_id} 20:01:27 checkout-api ERROR POST /orders 502 (db wait 1.24s)",
        f"{incident_id} 20:01:31 checkout-api WARN slow query orders_lookup avg=1.82s",
    ]


def fetch_metrics() -> dict[str, Any]:
    return {
        "window": "last_15m",
        "p99_latency_ms": 2380,
        "error_rate": 0.184,
        "db_pool_in_use": 100,
        "db_pool_size": 100,
        "db_pool_wait_ms": 1310,
        "cpu_percent": 46,
        "memory_percent": 64,
    }


def diagnose(logs: list[str], metrics: dict[str, Any]) -> str:
    return (
        "数据库连接池被慢查询耗尽：orders_lookup 平均 1.82s，连接池 "
        f"{metrics.get('db_pool_in_use')}/{metrics.get('db_pool_size')} 且等待 "
        f"{metrics.get('db_pool_wait_ms')}ms，导致 checkout-api 请求超时并返回 502。"
    )


def _alert_only_override(override: str) -> bool:
    text = override.lower()
    triggers = (
        "只告警",
        "仅告警",
        "不要重启",
        "不重启",
        "alert-only",
        "alert only",
        "notify only",
        "no restart",
    )
    return any(trigger in text for trigger in triggers)


def choose_action(override: str) -> dict[str, str]:
    if _alert_only_override(override):
        return {
            "type": "notify_only",
            "target": "oncall",
            "reason": "人工覆盖：不自动重启，仅升级告警",
        }
    return {
        "type": "restart_service",
        "target": "checkout-api",
        "reason": "释放泄漏的数据库连接并恢复可用性",
    }


def _read_ledger() -> dict[str, dict[str, Any]]:
    if not LEDGER_PATH.exists():
        return {}
    rows: dict[str, dict[str, Any]] = {}
    for line in LEDGER_PATH.read_text(encoding="utf-8").splitlines():
        try:
            record = json.loads(line)
        except ValueError:
            continue
        key = record.get("key")
        if key:
            rows[key] = record
    return rows


def perform_side_effect(key: str, action: dict[str, str]) -> dict[str, Any]:
    """模拟外部副作用，并用 incident 级幂等键防止重复执行。"""
    ledger = _read_ledger()
    if key in ledger:
        return {
            "key": key,
            "deduplicated": True,
            "recorded_at": ledger[key].get("recorded_at"),
            "action": action,
        }
    record = {"key": key, "recorded_at": utc_now(), "action": action}
    with LEDGER_PATH.open("a", encoding="utf-8") as handle:
        handle.write(json.dumps(record, ensure_ascii=False) + "\n")
    return {
        "key": key,
        "deduplicated": False,
        "recorded_at": record["recorded_at"],
        "action": action,
    }


def verify_action(action: dict[str, str]) -> dict[str, Any]:
    if action.get("type") == "notify_only":
        return {
            "healthy": False,
            "alerted": True,
            "p99_latency_ms": 2050,
            "note": "仅升级告警，未执行重启；错误率仍然偏高。",
        }
    return {
        "healthy": True,
        "alerted": False,
        "p99_latency_ms": 410,
        "error_rate": 0.006,
        "db_pool_in_use": 36,
        "note": "重启后 5 分钟窗口指标恢复正常。",
    }


def initial_state(query: str, incident_id: str, fail_step: int | None) -> dict[str, Any]:
    return {
        "query": query,
        "incident_id": incident_id,
        "next_step": 1,
        "plan": None,
        "logs": [],
        "log_error_count": 0,
        "metrics": {},
        "root_cause": "",
        "action": {},
        "action_result": {},
        "verification": {},
        "override": "",
        "override_applied": False,
        "fail_step": fail_step,
    }


async def execute(run_id: str, state: dict[str, Any]) -> None:
    if run_id in _ACTIVE:
        return
    _ACTIVE.add(run_id)
    run = Run(tm, run_id)
    current_step = int(state.get("next_step") or 1)
    try:
        while True:
            step = int(state.get("next_step") or 1)
            current_step = step
            if step > MAX_STEP:
                break

            # checkpoint 保存的是“执行该 step 之前”的状态。
            # 第 6 步会执行外部动作；从更早的 checkpoint 恢复都可能再次触达它，
            # 所以第 1..6 步的 checkpoint 都声明 irreversible，要求用户确认。
            run.checkpoint(
                step,
                state,
                forkable=True,
                side_effects="irreversible" if step <= ACTION_STEP else "none",
                agent_version=AGENT_VERSION,
                schema_version=SCHEMA_VERSION,
            )

            if state.get("fail_step") == step:
                state.pop("fail_step", None)
                raise RuntimeError(f"模拟故障：第 {step} 步失败（可从 checkpoint Fork 恢复）")

            override = str(state.get("override") or "").strip()
            if override and not state.get("override_applied"):
                run.event(
                    "User (Forked)",
                    "start",
                    f"人工干预: {override}",
                    step_id=step,
                    payload={"override": override},
                    client_event_id=f"{run.id}:s{step}:override",
                )
                state["override_applied"] = True

            if step == 1:
                plan = (
                    "1) 拉取 checkout-api 日志；2) 查询数据库连接池指标；"
                    "3) 定位根因；4) 执行受控处置并验证。"
                )
                run.event(
                    "Planner",
                    "thought",
                    f"计划: {plan}",
                    step_id=1,
                    payload={"plan": plan},
                    client_event_id=f"{run.id}:s1:plan",
                )
                state["plan"] = plan
                state["next_step"] = 2

            elif step == 2:
                action = run.event(
                    "Tool:logs",
                    "action",
                    "query_logs(service='checkout-api', window='15m')",
                    step_id=2,
                    client_event_id=f"{run.id}:s2:action",
                )
                await asyncio.sleep(0.2)
                logs = fetch_logs(str(state.get("incident_id") or ""))
                errors = sum("ERROR" in line for line in logs)
                run.event(
                    "Tool:logs",
                    "observation",
                    f"读取 {len(logs)} 条日志，发现 {errors} 条 ERROR，"
                    "集中在数据库超时与连接池等待。",
                    step_id=2,
                    parent_seq=action["seq"],
                    payload={"logs": logs, "log_error_count": errors},
                    client_event_id=f"{run.id}:s2:observation",
                )
                state["logs"] = logs
                state["log_error_count"] = errors
                state["next_step"] = 3

            elif step == 3:
                action = run.event(
                    "Tool:metrics",
                    "action",
                    "query_metrics(service='checkout-api', window='15m')",
                    step_id=3,
                    client_event_id=f"{run.id}:s3:action",
                )
                await asyncio.sleep(0.2)
                metrics = fetch_metrics()
                run.event(
                    "Tool:metrics",
                    "observation",
                    f"p99={metrics['p99_latency_ms']}ms, error_rate={metrics['error_rate']:.3f}, "
                    f"db_pool={metrics['db_pool_in_use']}/{metrics['db_pool_size']}, "
                    f"wait={metrics['db_pool_wait_ms']}ms",
                    step_id=3,
                    parent_seq=action["seq"],
                    payload={"metrics": metrics},
                    client_event_id=f"{run.id}:s3:observation",
                )
                state["metrics"] = metrics
                state["next_step"] = 4

            elif step == 4:
                root_cause = diagnose(state.get("logs") or [], state.get("metrics") or {})
                run.event(
                    "Diagnoser",
                    "thought",
                    f"根因: {root_cause}",
                    step_id=4,
                    payload={"root_cause": root_cause},
                    client_event_id=f"{run.id}:s4:diagnose",
                )
                state["root_cause"] = root_cause
                state["next_step"] = 5

            elif step == 5:
                action = choose_action(override)
                run.event(
                    "Decider",
                    "thought",
                    f"处置决策: {action['type']} -> {action['target']}；理由: {action['reason']}",
                    step_id=5,
                    payload={"action": action},
                    client_event_id=f"{run.id}:s5:decision",
                )
                state["action"] = action
                state["next_step"] = 6

            elif step == 6:
                # 如果干预是在恢复点 6 才传入的，仍然允许在动作前改主意。
                action = (
                    choose_action(override)
                    if _alert_only_override(override)
                    else (state.get("action") or choose_action(override))
                )
                if action != state.get("action"):
                    state["action"] = action
                action_key = (
                    f"{state.get('incident_id')}:{action['type']}:{action['target']}"
                )
                started = run.event(
                    "Executor",
                    "action",
                    f"外部动作: {action['type']} -> {action['target']} "
                    f"(idempotency_key={action_key})",
                    step_id=6,
                    payload={"action": action, "idempotency_key": action_key},
                    client_event_id=f"{run.id}:s6:action",
                )
                await asyncio.sleep(0.25)
                result = perform_side_effect(action_key, action)
                detail = "幂等命中，跳过重复副作用" if result["deduplicated"] else "已执行外部动作"
                run.event(
                    "Executor",
                    "observation",
                    f"{detail}；recorded_at={result['recorded_at']}",
                    step_id=6,
                    parent_seq=started["seq"],
                    payload={"action_result": result},
                    client_event_id=f"{run.id}:s6:observation",
                )
                state["action_result"] = result
                state["next_step"] = 7

            elif step == 7:
                action = state.get("action") or choose_action(override)
                verification = verify_action(action)
                run.event(
                    "Verifier",
                    "observation",
                    f"验证结果: {verification['note']}；p99={verification['p99_latency_ms']}ms",
                    step_id=7,
                    payload={"verification": verification},
                    client_event_id=f"{run.id}:s7:verify",
                )
                state["verification"] = verification
                state["next_step"] = 8

            else:  # step == 8
                action = state.get("action") or {}
                verification = state.get("verification") or {}
                result = state.get("action_result") or {}
                summary = (
                    f"事件 {state.get('incident_id')} 结论：{state.get('root_cause')} "
                    f"处置动作={action.get('type')}->{action.get('target')}，"
                    f"外部动作={'幂等命中' if result.get('deduplicated') else '已执行'}，"
                    f"验证={verification.get('note')}"
                )
                run.event(
                    "Reporter",
                    "finish",
                    summary,
                    step_id=8,
                    payload={"summary": summary, "incident_id": state.get("incident_id")},
                    client_event_id=f"{run.id}:s8:finish",
                )
                state["summary"] = summary
                state["next_step"] = 9
                # finish 事件已让平台把 run 置为 completed；再调用 finish 是幂等的。
                run.finish("completed")

            await asyncio.sleep(0.15)
    except Exception as exc:
        try:
            run.event(
                "Agent",
                "error",
                f"执行失败: {exc!r}",
                step_id=max(current_step, 1),
                payload={"error": type(exc).__name__, "message": str(exc)},
                status="error",
                client_event_id=f"{run.id}:s{current_step}:error",
            )
            run.finish("failed")
        except TimeMachineError:
            # run 已经终态或平台不可达，这里不再二次抛错。
            pass
    finally:
        _ACTIVE.discard(run_id)
        _DONE.add(run_id)


STATE_PAYLOAD_KEYS = (
    "plan",
    "logs",
    "log_error_count",
    "metrics",
    "root_cause",
    "action",
    "action_result",
    "verification",
)


def replay_state(
    current: dict[str, Any], parent_run_id: str, until_step: int
) -> dict[str, Any]:
    """replay 分叉不携带 checkpoint：从父 run 录制的事件 payload 重建前缀状态。"""
    if not parent_run_id:
        raise ValueError("replay callback is missing parent_run_id")
    state: dict[str, Any] = {"next_step": until_step, "override_applied": False}
    for event in tm.list_events(parent_run_id):
        if int(event.get("step_id") or 0) >= until_step:
            continue
        payload = event.get("payload")
        if not isinstance(payload, dict):
            continue
        for key in STATE_PAYLOAD_KEYS:
            if key in payload:
                state[key] = payload[key]
    query = str(current.get("input") or "")
    metadata = current.get("metadata") or {}
    state["query"] = query
    state["incident_id"] = metadata.get("incident_id") or incident_id_for(query)
    return state


@app.get("/health")
async def health() -> dict[str, Any]:
    return {
        "status": "ok",
        "agent_version": AGENT_VERSION,
        "callback_secret_configured": bool(CALLBACK_SECRET),
        "max_step": MAX_STEP,
    }


@app.post("/run")
async def start(request: Request) -> dict[str, Any]:
    body = await request.json()
    query = str(body.get("query") or "结账服务在高峰期返回 502，请排查并给出处置建议")
    resume_mode = str(body.get("resume_mode") or "resume")
    if resume_mode not in {"resume", "replay"}:
        raise HTTPException(status_code=400, detail="resume_mode must be resume or replay")
    incident_id = str(body.get("incident_id") or incident_id_for(query))
    raw_fail = body.get("fail_step")
    fail_step = int(raw_fail) if raw_fail not in (None, "") else None

    try:
        run = tm.start_run(
            "reference-resumable-agent",
            query,
            title=f"参考 Agent: {incident_id}",
            metadata={
                "framework": "fastapi-reference",
                "incident_id": incident_id,
            },
            resume_url=f"{PUBLIC_URL}/resume",
            resume_mode=resume_mode,
            agent_version=AGENT_VERSION,
        )
    except TimeMachineError as exc:
        raise HTTPException(status_code=502, detail=f"platform unavailable: {exc}") from exc

    spawn(execute(run.id, initial_state(query, incident_id, fail_step)))
    return {
        "run_id": run.id,
        "incident_id": incident_id,
        "agent_version": AGENT_VERSION,
        "resume_mode": resume_mode,
    }


@app.post("/resume")
async def resume(request: Request) -> dict[str, Any]:
    """平台 fork 回调：先校验 HMAC，再快速返回 2xx，后台续跑。"""
    raw = await request.body()
    try:
        verify_callback(CALLBACK_SECRET, request.headers, raw)
    except CallbackVerificationError as exc:
        raise HTTPException(status_code=401, detail=str(exc)) from exc
    try:
        body = json.loads(raw)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail="invalid callback JSON") from exc

    run_id = str(body.get("run_id") or "")
    if not run_id:
        raise HTTPException(status_code=400, detail="callback missing run_id")
    if run_id in _ACTIVE or run_id in _DONE:
        return {"accepted": True, "run_id": run_id, "duplicate": True}

    try:
        current = tm.get_run(run_id)
    except TimeMachineError as exc:
        raise HTTPException(status_code=502, detail=f"run lookup failed: {exc}") from exc
    if current.get("status") != "running":
        _DONE.add(run_id)
        return {"accepted": True, "run_id": run_id, "ignored": current.get("status")}

    mode = str(body.get("mode") or "resume")
    if mode == "replay":
        try:
            state = replay_state(
                current,
                str(body.get("parent_run_id") or ""),
                int(body.get("fork_from_step") or 0),
            )
        except ValueError as exc:
            raise HTTPException(status_code=409, detail=str(exc)) from exc
        except TimeMachineError as exc:
            raise HTTPException(status_code=502, detail=f"event lookup failed: {exc}") from exc
    else:
        meta = body.get("checkpoint_meta") or {}
        checkpoint_agent = meta.get("agent_version")
        if checkpoint_agent and checkpoint_agent != AGENT_VERSION:
            raise HTTPException(
                status_code=409,
                detail=(
                    "agent_version mismatch: checkpoint="
                    f"{checkpoint_agent} current={AGENT_VERSION}"
                ),
            )
        schema = meta.get("schema_version")
        if schema not in (None, 0, SCHEMA_VERSION):
            raise HTTPException(
                status_code=409,
                detail=f"unsupported checkpoint schema_version={schema}",
            )
        checkpoint = body.get("checkpoint")
        if not isinstance(checkpoint, dict) or not checkpoint:
            raise HTTPException(status_code=409, detail="resume fork delivered no checkpoint")
        state = dict(checkpoint)
        state.pop("fail_step", None)
        state["query"] = state.get("query") or current.get("input") or ""
        state["incident_id"] = state.get("incident_id") or (
            (current.get("metadata") or {}).get("incident_id")
            or incident_id_for(str(state["query"]))
        )
        state["next_step"] = int(
            state.get("next_step") or body.get("fork_from_step") or 1
        )

    new_override = str(body.get("override") or "")
    if new_override:
        # 新干预覆盖旧干预，并在当前恢复点重新播报一次。
        state["override"] = new_override
        state["override_applied"] = False
    else:
        state["override"] = str(state.get("override") or "")

    spawn(execute(run_id, state))
    return {"accepted": True, "run_id": run_id, "mode": mode}


if __name__ == "__main__":
    port = int(os.environ.get("PORT", "9000"))
    uvicorn.run(app, host="0.0.0.0", port=port)
