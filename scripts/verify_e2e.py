#!/usr/bin/env python3
"""端到端验收：真实启动 Go 后端、FastAPI 参考 Agent、Next 前端，走通：
运行 -> checkpoint -> fork(HMAC) -> 子 run -> 幂等 -> SSE -> BFF 读代理 -> 加密落库。

用法（先构建前端）：
    $env:GOCACHE = "D:\\agent\\.gocache"
    npm.cmd run build              # 在 frontend/ 下
    python scripts/verify_e2e.py
"""
from __future__ import annotations

import json
import os
import secrets
import shutil
import socket
import sqlite3
import subprocess
import sys
import time
import urllib.error
import urllib.request
import uuid
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[1]
FRONTEND = ROOT / "frontend"
BACKEND = ROOT / "backend"
AGENT_MAIN = ROOT / "examples" / "resumable_agent" / "main.py"
WORK = ROOT / ".e2e"
DB_PATH = WORK / "verify.db"
LOG_DIR = WORK / "logs"
DOCS = ROOT / "docs"
AGENT_STATE = WORK / "agent-state"
sys.path.insert(0, str(ROOT / "sdks" / "python"))

from timemachine import Client, TimeMachineError  # noqa: E402

CHECKS: list[dict[str, Any]] = []
DATA: dict[str, Any] = {}
STARTED: list[dict[str, Any]] = []
FAILURE: str | None = None


def check(name: str, condition: bool, detail: str = "") -> None:
    entry = {"name": name, "passed": bool(condition), "detail": detail}
    CHECKS.append(entry)
    print(("PASS " if condition else "FAIL ") + name + (f" — {detail}" if detail else ""))
    if not condition:
        raise AssertionError(name + (f": {detail}" if detail else ""))


def now() -> str:
    return datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds")


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


def request(
    url: str,
    *,
    method: str = "GET",
    body: Any = None,
    token: str | None = None,
    headers: dict[str, str] | None = None,
    timeout: float = 20.0,
) -> tuple[int, dict[str, str], bytes]:
    payload: bytes | None = None
    merged = dict(headers or {})
    if body is not None:
        if isinstance(body, bytes):
            payload = body
        elif isinstance(body, str):
            payload = body.encode("utf-8")
        else:
            payload = json.dumps(body, ensure_ascii=False).encode("utf-8")
            merged.setdefault("Content-Type", "application/json")
    if token:
        merged["Authorization"] = f"Bearer {token}"
    req = urllib.request.Request(url, data=payload, method=method, headers=merged)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, {k.lower(): v for k, v in resp.headers.items()}, resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, {k.lower(): v for k, v in exc.headers.items()}, exc.read()


def json_body(raw: bytes) -> Any:
    return json.loads(raw.decode("utf-8")) if raw else None


def tail(path: Path, limit: int = 4000) -> str:
    if not path.exists():
        return "<no log>"
    text = path.read_text(encoding="utf-8", errors="replace")
    return text[-limit:]


def start_process(name: str, cmd: list[str], cwd: Path, env: dict[str, str], log_path: Path) -> dict[str, Any]:
    log_path.parent.mkdir(parents=True, exist_ok=True)
    with log_path.open("wb") as log_handle:
        kwargs: dict[str, Any] = {
            "cwd": str(cwd),
            "env": env,
            "stdin": subprocess.DEVNULL,
            "stdout": log_handle,
            "stderr": subprocess.STDOUT,
        }
        if os.name == "nt":
            kwargs["creationflags"] = subprocess.CREATE_NEW_PROCESS_GROUP
        proc = subprocess.Popen(cmd, **kwargs)
    entry = {"name": name, "proc": proc, "log": log_path}
    STARTED.append(entry)
    return entry


def stop_process(entry: dict[str, Any]) -> None:
    proc = entry["proc"]
    if proc.poll() is not None:
        return
    if os.name == "nt":
        subprocess.run(
            ["taskkill", "/PID", str(proc.pid), "/T", "/F"],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            check=False,
        )
    else:
        proc.terminate()
    try:
        proc.wait(timeout=8)
    except subprocess.TimeoutExpired:
        proc.kill()


def stop_all() -> None:
    for entry in reversed(STARTED):
        stop_process(entry)


def wait_http(url: str, service: str, entry: dict[str, Any], timeout: float = 45.0) -> None:
    deadline = time.time() + timeout
    last_error = ""
    while time.time() < deadline:
        if entry["proc"].poll() is not None:
            raise AssertionError(
                f"{service} exited early with {entry['proc'].returncode}\n{tail(entry['log'])}"
            )
        try:
            status, _, _ = request(url, timeout=3.0)
            if status == 200:
                return
            last_error = f"HTTP {status}"
        except Exception as exc:  # noqa: BLE001
            last_error = str(exc)
        time.sleep(0.35)
    raise AssertionError(f"{service} did not become ready: {last_error}\n{tail(entry['log'])}")


def poll_run_sdk(client: Client, run_id: str, targets: set[str], timeout: float = 40.0) -> dict[str, Any]:
    deadline = time.time() + timeout
    last: dict[str, Any] | None = None
    while time.time() < deadline:
        last = client.get_run(run_id)
        if last.get("status") in targets:
            return last
        time.sleep(0.3)
    raise AssertionError(f"run {run_id} did not reach {sorted(targets)}; last={last}")


def poll_run_bff(frontend: str, run_id: str, targets: set[str], timeout: float = 40.0) -> dict[str, Any]:
    deadline = time.time() + timeout
    last: dict[str, Any] | None = None
    while time.time() < deadline:
        status, _, raw = request(f"{frontend}/api/proxy/runs/{run_id}")
        if status == 200:
            last = json_body(raw)
            if last.get("status") in targets:
                return last
        time.sleep(0.3)
    raise AssertionError(f"BFF run {run_id} did not reach {sorted(targets)}; last={last}")


def steps_of(events: list[dict[str, Any]]) -> list[int]:
    return [int(event.get("step_id") or 0) for event in events]


def verify_backend() -> None:
    frontend = os.environ["_E2E_FRONTEND"]
    backend = os.environ["_E2E_BACKEND"]
    agent = os.environ["_E2E_AGENT"]
    api_key = os.environ["_E2E_API_KEY"]
    read_key = os.environ["_E2E_READ_KEY"]

    client = Client(backend, api_key)

    # ---- 1. 读接口鉴权 + BFF 隐藏读 Key ----
    status, _, _ = request(f"{backend}/api/v1/runs")
    check("读接口拒绝匿名访问", status == 401, f"HTTP {status}")
    status, _, _ = request(f"{backend}/api/v1/runs", token=read_key)
    check("读接口接受 Read Key", status == 200, f"HTTP {status}")
    status, _, raw = request(f"{frontend}/api/proxy/runs", headers={"Accept": "application/json"})
    check("BFF 用服务端 Read Key 代理列表", status == 200 and "runs" in (json_body(raw) or {}), f"HTTP {status}")
    status, _, _ = request(f"{frontend}/api/proxy/healthz")
    check("BFF 只放行白名单读路径", status == 404, f"HTTP {status}")
    status, _, raw = request(f"{frontend}/")
    check("前端页面可访问", status == 200 and b"Time Machine" in raw, f"HTTP {status}")

    # ---- 2. BFF demo：写 Key 只留在服务端 ----
    status, _, raw = request(
        f"{frontend}/api/demo/runs",
        method="POST",
        body={"query": "e2e demo query"},
        headers={"Content-Type": "application/json"},
    )
    check("BFF 启动内置 demo", status == 202, f"HTTP {status}")
    demo = json_body(raw)
    demo_done = poll_run_bff(frontend, demo["id"], {"completed"}, timeout=20)
    check("demo 通过 BFF 订阅并完成", demo_done.get("status") == "completed", str(demo_done.get("status")))
    status, _, raw = request(f"{frontend}/api/proxy/runs/{demo['id']}/events?after_seq=0")
    check("BFF 代理事件读取", status == 200 and len((json_body(raw) or {}).get("events", [])) >= 6, f"HTTP {status}")

    # ---- 3. 成功 run -> resume fork（HMAC + checkpoint + 副作用确认 + override） ----
    incident = f"INC-E2E-{uuid.uuid4().hex[:8].upper()}"
    status, _, raw = request(
        f"{agent}/run",
        method="POST",
        body={"incident_id": incident, "resume_mode": "resume", "query": "结账服务 502"},
        headers={"Content-Type": "application/json"},
    )
    check("参考 Agent 创建 run", status == 200, f"HTTP {status} {raw[:200]!r}")
    parent_id = json_body(raw)["run_id"]
    parent = poll_run_sdk(client, parent_id, {"completed"})
    check("参考 Agent 成功完成 8 步", parent.get("status") == "completed" and parent.get("agent_version") == "tm-reference-agent-2.0.0", str(parent.get("status")))
    parent_events = client.list_events(parent_id)
    parent_steps = steps_of(parent_events)
    check("父 run 事件覆盖 step 1..8 且单调", sorted(set(parent_steps)) == list(range(1, 9)) and parent_steps == sorted(parent_steps), f"steps={sorted(set(parent_steps))}")
    finish_events = [e for e in parent_events if e.get("event_type") == "finish"]
    check("父 run 有 finish 事件", len(finish_events) == 1, f"{len(finish_events)}")

    # 加密落库：API 返回明文，但数据库里是 enc:v1 密文。
    conn = sqlite3.connect(DB_PATH)
    try:
        content = conn.execute("SELECT content FROM events WHERE run_id=? LIMIT 1", (parent_id,)).fetchone()[0]
        state = conn.execute("SELECT state FROM checkpoints WHERE run_id=? LIMIT 1", (parent_id,)).fetchone()[0]
    finally:
        conn.close()
    check("事件 content 静态加密", content.startswith("enc:v1:"), content[:20])
    check("checkpoint state 静态加密", state.startswith("enc:v1:"), state[:20])

    info = client.get_fork_info(parent_id, 6)
    check(
        "fork-info 暴露实际恢复点与不可逆副作用",
        info.get("can_fork") is True
        and info.get("requires_confirmation") is True
        and info.get("fork_from_step") == 6
        and (info.get("checkpoint") or {}).get("side_effects") == "irreversible",
        json.dumps(info, ensure_ascii=False)[:300],
    )

    no_confirm_key = uuid.uuid4().hex
    try:
        client.fork_run(parent_id, 6, idempotency_key=no_confirm_key)
        check("未确认不可逆副作用时拒绝 fork", False, "fork unexpectedly succeeded")
    except TimeMachineError as exc:
        check(
            "未确认不可逆副作用时拒绝 fork",
            exc.status == 409 and exc.code == "side_effects_require_confirmation",
            f"status={exc.status} code={exc.code}",
        )

    fork_key = uuid.uuid4().hex
    child = client.fork_run(
        parent_id,
        6,
        override="只告警，不要重启",
        allow_side_effects=True,
        idempotency_key=fork_key,
    )
    child_retry = client.fork_run(
        parent_id,
        6,
        override="只告警，不要重启",
        allow_side_effects=True,
        idempotency_key=fork_key,
    )
    check("fork 幂等键重试返回同一子 run", child.id == child_retry.id, child.id)

    child_done = poll_run_sdk(client, child.id, {"completed"})
    check(
        "resume 子 run 落点正确",
        child_done.get("parent_run_id") == parent_id
        and child_done.get("kind") == "fork"
        and child_done.get("fork_from_step") == 6
        and child_done.get("fork_requested_step") == 6
        and child_done.get("checkpoint_step") == 6
        and child_done.get("override") == "只告警，不要重启"
        and child_done.get("status") == "completed",
        json.dumps({k: child_done.get(k) for k in ("fork_from_step", "fork_requested_step", "checkpoint_step", "status")}, ensure_ascii=False),
    )
    child_events = client.list_events(child.id)
    prefix_events = [e for e in child_events if int(e["step_id"]) < 6]
    expected_prefix = [e for e in parent_events if int(e["step_id"]) < 6]
    check(
        "resume 只复制 checkpoint 之前的前缀",
        len(prefix_events) == len(expected_prefix) and [e["seq"] for e in prefix_events] == list(range(1, len(expected_prefix) + 1)),
        f"copied={len(prefix_events)} expected={len(expected_prefix)}",
    )
    override_events = [e for e in child_events if e.get("node_name") == "User (Forked)"]
    check("子 run 收到用户覆盖指令", len(override_events) == 1 and "只告警" in override_events[0]["content"], override_events[0]["content"] if override_events else "missing")
    executor_events = [e for e in child_events if e.get("node_name") == "Executor" and e.get("event_type") == "action"]
    action_type = ((executor_events[0].get("payload") or {}).get("action") or {}).get("type") if executor_events else None
    check("override 改变了子 run 的处置动作", action_type == "notify_only", str(action_type))
    child_steps = steps_of(child_events)
    check(
        "子 run 事件 seq 无重复且 step 单调",
        child_steps == sorted(child_steps)
        and len({e["seq"] for e in child_events}) == len(child_events),
        f"{len(child_events)} events",
    )
    check("子 run 有 finish 事件", any(e.get("event_type") == "finish" for e in child_events), "")

    # ---- 4. BFF fork 路由：浏览器侧真正走的路径 ----
    status, _, raw = request(f"{frontend}/api/proxy/runs/{parent_id}/fork-info?from_step=8")
    bff_info = json_body(raw) if status == 200 else {}
    check(
        "BFF 代理 fork-info",
        status == 200 and bff_info.get("can_fork") is True and bff_info.get("requires_confirmation") is False,
        f"HTTP {status} {str(bff_info)[:200]}",
    )
    bff_key = uuid.uuid4().hex
    status, _, raw = request(
        f"{frontend}/api/runs/{parent_id}/fork",
        method="POST",
        body={
            "from_step": 8,
            "override": "",
            "allow_side_effects": False,
            "idempotency_key": bff_key,
        },
        headers={"Content-Type": "application/json"},
    )
    check("BFF 代理 fork", status == 201, f"HTTP {status} {raw[:200]!r}")
    bff_child = json_body(raw)
    status, headers, _ = request(
        f"{frontend}/api/runs/{parent_id}/fork",
        method="POST",
        body={
            "from_step": 8,
            "override": "",
            "allow_side_effects": False,
            "idempotency_key": bff_key,
        },
        headers={"Content-Type": "application/json"},
    )
    check(
        "BFF 透传幂等重放头",
        status == 200 and headers.get("idempotent-replay") == "true",
        f"HTTP {status} header={headers.get('idempotent-replay')!r}",
    )
    bff_child_done = poll_run_sdk(client, bff_child["id"], {"completed"})
    check("BFF 创建的 fork 子 run 完成", bff_child_done.get("status") == "completed" and bff_child_done.get("checkpoint_step") == 8, str(bff_child_done.get("status")))

    # ---- 5. 失败 run -> 从失败点前的 checkpoint 恢复 ----
    failed_incident = f"INC-E2E-FAIL-{uuid.uuid4().hex[:6].upper()}"
    status, _, raw = request(
        f"{agent}/run",
        method="POST",
        body={"incident_id": failed_incident, "resume_mode": "resume", "fail_step": 4},
        headers={"Content-Type": "application/json"},
    )
    check("参考 Agent 创建故障注入 run", status == 200, f"HTTP {status}")
    failed_id = json_body(raw)["run_id"]
    failed = poll_run_sdk(client, failed_id, {"failed"})
    check("故障注入 run 失败", failed.get("status") == "failed", str(failed.get("status")))
    failed_events = client.list_events(failed_id)
    check("失败 run 有 error 事件", any(e.get("status") == "error" for e in failed_events), "")

    failed_info = client.get_fork_info(failed_id, 4)
    check("失败 run 也可查询 fork-info", failed_info.get("can_fork") is True and failed_info.get("fork_from_step") == 4, json.dumps(failed_info, ensure_ascii=False)[:200])
    recovered = client.fork_run(failed_id, 4, allow_side_effects=True, idempotency_key=uuid.uuid4().hex)
    recovered_done = poll_run_sdk(client, recovered.id, {"completed"})
    check(
        "失败 run 从 checkpoint 恢复成功",
        recovered_done.get("status") == "completed"
        and recovered_done.get("fork_from_step") == 4
        and recovered_done.get("checkpoint_step") == 4,
        json.dumps({k: recovered_done.get(k) for k in ("status", "fork_from_step", "checkpoint_step")}, ensure_ascii=False),
    )

    # ---- 6. replay 模式：复制录制前缀、无 checkpoint、Agent 重建状态 ----
    replay_incident = f"INC-E2E-REPLAY-{uuid.uuid4().hex[:6].upper()}"
    status, _, raw = request(
        f"{agent}/run",
        method="POST",
        body={"incident_id": replay_incident, "resume_mode": "replay", "query": "结账服务 502"},
        headers={"Content-Type": "application/json"},
    )
    check("参考 Agent 创建 replay run", status == 200, f"HTTP {status}")
    replay_parent_id = json_body(raw)["run_id"]
    replay_parent = poll_run_sdk(client, replay_parent_id, {"completed"})
    check("replay 父 run 完成", replay_parent.get("status") == "completed", str(replay_parent.get("status")))
    replay_info = client.get_fork_info(replay_parent_id, 3)
    check(
        "replay fork-info 无 checkpoint 但要求确认副作用",
        replay_info.get("can_fork") is True
        and replay_info.get("mode") == "replay"
        and replay_info.get("fork_from_step") == 3
        and replay_info.get("requires_confirmation") is True
        and replay_info.get("reason") == "side_effects_require_confirmation"
        and "checkpoint" not in replay_info,
        json.dumps(replay_info, ensure_ascii=False)[:200],
    )
    status, _, raw = request(
        f"{backend}/api/v1/runs/{replay_parent_id}/fork",
        method="POST",
        body={"from_step": 3, "override": "只告警，不要重启", "idempotency_key": uuid.uuid4().hex},
        token=api_key,
    )
    err = (json_body(raw) or {}).get("error") or {}
    check(
        "replay 未确认副作用时拒绝 fork",
        status == 409 and err.get("code") == "side_effects_require_confirmation",
        f"HTTP {status} code={err.get('code')}",
    )
    replay_child = client.fork_run(
        replay_parent_id,
        3,
        override="只告警，不要重启",
        allow_side_effects=True,
        idempotency_key=uuid.uuid4().hex,
    )
    replay_done = poll_run_sdk(client, replay_child.id, {"completed"})
    replay_events = client.list_events(replay_child.id)
    replay_parent_events = client.list_events(replay_parent_id)
    replay_prefix = [e for e in replay_parent_events if int(e["step_id"]) < 3]
    replay_steps = steps_of(replay_events)
    replay_actions = [e for e in replay_events if e.get("node_name") == "Executor" and e.get("event_type") == "action"]
    replay_action_type = ((replay_actions[0].get("payload") or {}).get("action") or {}).get("type") if replay_actions else None
    check(
        "replay 子 run 从第 3 步继续且无 checkpoint",
        replay_done.get("status") == "completed"
        and replay_done.get("checkpoint_step", 0) == 0
        and replay_done.get("fork_from_step") == 3
        and replay_done.get("resume_mode") == "replay",
        json.dumps({k: replay_done.get(k) for k in ("status", "checkpoint_step", "fork_from_step", "resume_mode")}, ensure_ascii=False),
    )
    check(
        "replay 复制 step<3 前缀、之后由 Agent 重建并执行",
        len([e for e in replay_events if int(e["step_id"]) < 3]) == len(replay_prefix)
        and replay_steps == sorted(replay_steps)
        and sorted(set(replay_steps)) == list(range(1, 9))
        and replay_action_type == "notify_only",
        f"prefix={len(replay_prefix)} steps={sorted(set(replay_steps))} action={replay_action_type}",
    )

    # ---- 7. 回调鉴权 + BFF SSE ----
    status, _, _ = request(
        f"{agent}/resume",
        method="POST",
        body={"run_id": "not-a-real-run", "mode": "resume"},
        headers={"Content-Type": "application/json"},
    )
    check("Agent 拒绝无签名回调", status == 401, f"HTTP {status}")
    status, _, raw = request(
        f"{frontend}/api/proxy/runs/{parent_id}/stream?after_seq=0",
        headers={"Accept": "text/event-stream"},
        timeout=20,
    )
    check(
        "BFF 代理 SSE 历史 + done",
        status == 200 and b"data: " in raw and b'"type":"done"' in raw,
        f"HTTP {status}, bytes={len(raw)}",
    )

    DATA.update(
        {
            "demo_run_id": demo["id"],
            "resume_parent_id": parent_id,
            "resume_child_id": child.id,
            "bff_child_id": bff_child["id"],
            "failed_parent_id": failed_id,
            "recovered_child_id": recovered.id,
            "replay_parent_id": replay_parent_id,
            "replay_child_id": replay_child.id,
            "parent_event_count": len(parent_events),
            "child_event_count": len(child_events),
        }
    )


def write_report(passed: bool) -> None:
    DOCS.mkdir(parents=True, exist_ok=True)
    lines = [
        "# E2E 验收记录",
        "",
        f"- 生成时间：{now()}",
        "- 执行命令：`python scripts/verify_e2e.py`",
        f"- 环境：{sys.platform} / Python {sys.version.split()[0]}",
        "- 临时数据库：`.e2e/verify.db`（`TM_ENCRYPTION_KEY` 已开启）",
        f"- 结果：**{'全部通过' if passed else '存在失败'}**（{sum(1 for c in CHECKS if c['passed'])}/{len(CHECKS)} 项通过）",
        "",
        "## 检查项",
        "",
        "| 检查 | 结果 | 说明 |",
        "| --- | --- | --- |",
    ]
    for item in CHECKS:
        detail = item["detail"].replace("|", "\\|").replace("\n", " ")[:220]
        lines.append(f"| {item['name']} | {'PASS' if item['passed'] else 'FAIL'} | {detail} |")
    if DATA:
        lines += ["", "## 本次测试数据", ""]
        lines += [f"- `{k}`: `{v}`" for k, v in DATA.items()]
    if FAILURE:
        lines += ["", "## 失败现场", "", "```", FAILURE[-4000:], "```"]
    lines += [
        "",
        "## 覆盖到的路径",
        "",
        "- FastAPI 参考 Agent：8 步真实流程、checkpoint、HMAC 回调、幂等事件/动作、失败注入、从失败点恢复、replay 状态重建。",
        "- Go 平台：读接口鉴权、原语写入、fork-info、副作用确认、fork 幂等、回调重试（Go 单测覆盖）、静态加密落库。",
        "- Next BFF：读代理、写代理、fork 代理、幂等头透传、SSE 代理、内置 demo。",
        "- 本脚本不启动浏览器，因此未覆盖点击交互与视觉布局；这部分由 `npm run lint` / `npm run build` 与人工浏览器检查覆盖。",
    ]
    (DOCS / "E2E_EVIDENCE.md").write_text("\n".join(lines) + "\n", encoding="utf-8")


def main() -> int:
    global FAILURE
    WORK.mkdir(parents=True, exist_ok=True)
    LOG_DIR.mkdir(parents=True, exist_ok=True)
    shutil.rmtree(AGENT_STATE, ignore_errors=True)
    for suffix in ("", "-wal", "-shm"):
        path = Path(str(DB_PATH) + suffix)
        if path.exists():
            path.unlink()
    docs = DOCS / "E2E_EVIDENCE.md"
    if docs.exists():
        docs.unlink()

    if not (FRONTEND / ".next" / "BUILD_ID").exists():
        print("前端还没有生产构建，请先在 frontend/ 运行 npm.cmd run build", file=sys.stderr)
        return 2
    next_bin = FRONTEND / "node_modules" / "next" / "dist" / "bin" / "next"
    if not next_bin.exists():
        print(f"找不到 Next CLI: {next_bin}", file=sys.stderr)
        return 2

    env = os.environ.copy()
    env.setdefault("GOCACHE", str(ROOT / ".gocache"))
    backend_bin = WORK / "time-machine-verify.exe" if os.name == "nt" else WORK / "time-machine-verify"
    print("building backend ...")
    subprocess.run(
        ["go", "build", "-o", str(backend_bin), "."],
        cwd=str(BACKEND),
        env=env,
        check=True,
    )

    backend_port = free_port()
    agent_port = free_port()
    frontend_port = free_port()
    backend_url = f"http://127.0.0.1:{backend_port}"
    agent_url = f"http://127.0.0.1:{agent_port}"
    frontend_url = f"http://127.0.0.1:{frontend_port}"

    api_key = secrets.token_hex(16)
    read_key = secrets.token_hex(16)
    callback_secret = secrets.token_hex(16)
    encryption_key = secrets.token_hex(16)

    os.environ.update(
        {
            "_E2E_BACKEND": backend_url,
            "_E2E_AGENT": agent_url,
            "_E2E_FRONTEND": frontend_url,
            "_E2E_API_KEY": api_key,
            "_E2E_READ_KEY": read_key,
        }
    )

    backend_env = env.copy()
    backend_env.update(
        {
            "TM_ADDR": f"127.0.0.1:{backend_port}",
            "TM_DB": str(DB_PATH),
            "TM_API_KEY": api_key,
            "TM_READ_KEY": read_key,
            "TM_CALLBACK_SECRET": callback_secret,
            "TM_ENCRYPTION_KEY": encryption_key,
            "TM_PUBLIC_URL": backend_url,
            "TM_ALLOW_PRIVATE_CALLBACKS": "1",
            "TM_ALLOW_ORIGINS": frontend_url,
            "TM_DEMO": "1",
        }
    )
    agent_env = env.copy()
    existing_pythonpath = agent_env.get("PYTHONPATH", "")
    agent_env.update(
        {
            "TM_BASE": backend_url,
            "TM_API_KEY": api_key,
            "PUBLIC_URL": agent_url,
            "TM_CALLBACK_SECRET": callback_secret,
            "DEMO_STATE_DIR": str(AGENT_STATE),
            "PORT": str(agent_port),
            "PYTHONPATH": str(ROOT / "sdks" / "python")
            + (os.pathsep + existing_pythonpath if existing_pythonpath else ""),
            "PYTHONUNBUFFERED": "1",
            "PYTHONIOENCODING": "utf-8",
        }
    )
    frontend_env = env.copy()
    frontend_env.update(
        {
            "TM_BACKEND_URL": backend_url,
            "TM_API_KEY": api_key,
            "TM_READ_KEY": read_key,
            "NEXT_TELEMETRY_DISABLED": "1",
            "NODE_ENV": "production",
        }
    )

    print(f"starting backend={backend_url} agent={agent_url} frontend={frontend_url}")
    backend_entry = start_process("backend", [str(backend_bin)], BACKEND, backend_env, LOG_DIR / "backend.log")
    agent_entry = start_process("agent", [sys.executable, str(AGENT_MAIN)], ROOT, agent_env, LOG_DIR / "agent.log")
    frontend_entry = start_process(
        "frontend",
        ["node", str(next_bin), "start", "-p", str(frontend_port)],
        FRONTEND,
        frontend_env,
        LOG_DIR / "frontend.log",
    )
    try:
        wait_http(f"{backend_url}/healthz", "backend", backend_entry)
        wait_http(f"{agent_url}/health", "agent", agent_entry)
        wait_http(f"{frontend_url}/", "frontend", frontend_entry, timeout=60)
        verify_backend()
        passed = True
    except Exception as exc:  # noqa: BLE001
        FAILURE = f"{type(exc).__name__}: {exc}"
        print(f"FAILED: {FAILURE}", file=sys.stderr)
        for entry in STARTED:
            print(f"--- {entry['name']} log tail ---", file=sys.stderr)
            print(tail(entry["log"], 2000), file=sys.stderr)
        passed = False
    finally:
        for entry in STARTED:
            if entry["proc"].poll() not in (None, 0):
                print(f"--- {entry['name']} log tail ---", file=sys.stderr)
                print(tail(entry["log"], 2000), file=sys.stderr)
        stop_all()
        write_report(passed)
        print(f"report: {DOCS / 'E2E_EVIDENCE.md'}")
    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
