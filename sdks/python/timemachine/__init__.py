from __future__ import annotations

import hashlib
import hmac
import json
import time
import urllib.error
import urllib.request
import uuid
from contextlib import contextmanager
from typing import Any, Iterator, Mapping


class TimeMachineError(RuntimeError):
    """平台返回非 2xx，或网络不可达。"""

    def __init__(
        self,
        message: str,
        *,
        status: int | None = None,
        code: str | None = None,
        detail: Any = None,
    ) -> None:
        super().__init__(message)
        self.status = status
        self.code = code
        self.detail = detail


class CallbackVerificationError(TimeMachineError):
    """回调签名缺失、过期或不匹配。"""


def _header(headers: Mapping[str, str], name: str) -> str:
    target = name.lower()
    for key, value in headers.items():
        if key.lower() == target:
            return value
    return ""


def verify_callback(
    secret: str,
    headers: Mapping[str, str],
    body: bytes,
    *,
    max_skew_seconds: int = 300,
) -> None:
    """校验平台回调。成功返回 None，失败抛 CallbackVerificationError。

    平台对 ``<unix_seconds>.<raw_body>`` 计算 HMAC-SHA256，并放在：
    - ``X-TM-Timestamp``：Unix 秒
    - ``X-TM-Signature``：``sha256=<hex>``

    必须用原始请求体字节校验，不能先反序列化再重新序列化。
    """
    if not secret:
        raise CallbackVerificationError("callback secret is empty")
    timestamp = _header(headers, "X-TM-Timestamp").strip()
    signature = _header(headers, "X-TM-Signature").strip()
    if not timestamp or not signature:
        raise CallbackVerificationError("missing X-TM-Timestamp or X-TM-Signature")
    try:
        ts = int(timestamp)
    except ValueError as exc:
        raise CallbackVerificationError("invalid X-TM-Timestamp") from exc
    if abs(time.time() - ts) > max_skew_seconds:
        raise CallbackVerificationError("callback timestamp is outside the allowed window")
    message = timestamp.encode("ascii") + b"." + body
    expected = "sha256=" + hmac.new(
        secret.encode("utf-8"), message, hashlib.sha256
    ).hexdigest()
    if not hmac.compare_digest(expected, signature):
        raise CallbackVerificationError("callback signature mismatch")


class Client:
    def __init__(
        self,
        base_url: str,
        api_key: str,
        timeout: float = 10.0,
        *,
        retries: int = 2,
        retry_backoff: float = 0.4,
    ) -> None:
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.timeout = timeout
        self.retries = max(0, retries)
        self.retry_backoff = retry_backoff

    @staticmethod
    def _decode_error(raw: bytes) -> tuple[str, Any]:
        try:
            data = json.loads(raw.decode("utf-8", errors="replace"))
        except (ValueError, TypeError):
            return raw.decode("utf-8", errors="replace"), None
        error = data.get("error") if isinstance(data, dict) else None
        if isinstance(error, dict):
            return str(error.get("message") or raw.decode("utf-8", errors="replace")), data
        return raw.decode("utf-8", errors="replace"), data

    def _request(
        self,
        method: str,
        path: str,
        body: dict[str, Any] | None = None,
        *,
        headers: Mapping[str, str] | None = None,
    ) -> Any:
        data = None
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
        attempts = self.retries + 1
        last_error: Exception | None = None
        for attempt in range(attempts):
            request_headers = {
                "Accept": "application/json",
                "Content-Type": "application/json",
                "Authorization": f"Bearer {self.api_key}",
                "User-Agent": "timemachine-python-sdk/0.1",
            }
            if headers:
                request_headers.update(headers)
            req = urllib.request.Request(
                self.base_url + path,
                data=data,
                method=method,
                headers=request_headers,
            )
            try:
                with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                    raw = resp.read()
                    return json.loads(raw) if raw else None
            except urllib.error.HTTPError as exc:
                raw = exc.read()
                message, detail = self._decode_error(raw)
                code = None
                if isinstance(detail, dict) and isinstance(detail.get("error"), dict):
                    code = detail["error"].get("code")
                # 4xx（除 429）不重试；5xx / 429 是暂时性失败。
                retryable = exc.code == 429 or exc.code >= 500
                if retryable and attempt < attempts - 1:
                    time.sleep(self.retry_backoff * (2**attempt))
                    continue
                raise TimeMachineError(
                    f"HTTP {exc.code}: {message}",
                    status=exc.code,
                    code=code,
                    detail=detail,
                ) from exc
            except (urllib.error.URLError, TimeoutError, OSError) as exc:
                reason = getattr(exc, "reason", exc)
                last_error = TimeMachineError(f"request failed: {reason}")
                if attempt < attempts - 1:
                    time.sleep(self.retry_backoff * (2**attempt))
                    continue
                raise last_error from exc
        raise last_error or TimeMachineError("request failed")

    def start_run(
        self,
        agent_name: str,
        input: str,
        *,
        title: str = "",
        metadata: dict[str, Any] | None = None,
        resume_url: str | None = None,
        resume_mode: str = "none",
        agent_version: str | None = None,
        parent_run_id: str | None = None,
        kind: str | None = None,
        idempotency_key: str | None = None,
    ) -> "Run":
        payload: dict[str, Any] = {
            "agent_name": agent_name,
            "input": input,
            "title": title or agent_name,
            "metadata": metadata or {},
            "resume_mode": resume_mode,
            # 自动生成：调用方重试或 SDK 网络重试都不会创建重复 run。
            "idempotency_key": idempotency_key or uuid.uuid4().hex,
        }
        if resume_url:
            payload["resume_url"] = resume_url
        if agent_version:
            payload["agent_version"] = agent_version
        if parent_run_id:
            payload["parent_run_id"] = parent_run_id
        if kind:
            payload["kind"] = kind
        data = self._request("POST", "/api/v1/runs", payload)
        return Run(self, data["id"])

    def get_run(self, run_id: str) -> dict[str, Any]:
        return self._request("GET", f"/api/v1/runs/{run_id}")

    def list_events(self, run_id: str, after_seq: int = 0) -> list[dict[str, Any]]:
        data = self._request(
            "GET", f"/api/v1/runs/{run_id}/events?after_seq={after_seq}"
        )
        return data["events"]

    def get_fork_info(self, run_id: str, from_step: int) -> dict[str, Any]:
        return self._request(
            "GET", f"/api/v1/runs/{run_id}/fork-info?from_step={from_step}"
        )

    def fork_run(
        self,
        run_id: str,
        from_step: int,
        *,
        override: str = "",
        allow_side_effects: bool = False,
        idempotency_key: str | None = None,
    ) -> "Run":
        data = self._request(
            "POST",
            f"/api/v1/runs/{run_id}/fork",
            {
                "from_step": from_step,
                "override": override,
                "allow_side_effects": allow_side_effects,
                "idempotency_key": idempotency_key or uuid.uuid4().hex,
            },
        )
        return Run(self, data["id"])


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
        client_event_id: str | None = None,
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
                    # 自动生成幂等键：批量重试 / 响应丢失重试不会重复入库。
                    "client_event_id": client_event_id or uuid.uuid4().hex,
                }
            ]
        }
        data = self.client._request("POST", f"/api/v1/runs/{self.id}/events", body)
        return data["events"][0]

    def checkpoint(
        self,
        step_id: int,
        state: dict[str, Any],
        *,
        forkable: bool = True,
        side_effects: str = "none",
        agent_version: str | None = None,
        schema_version: int | None = None,
    ) -> dict[str, Any]:
        body: dict[str, Any] = {
            "step_id": step_id,
            "state": state,
            "forkable": forkable,
            "side_effects": side_effects,
        }
        if agent_version:
            body["agent_version"] = agent_version
        if schema_version:
            body["schema_version"] = schema_version
        return self.client._request(
            "POST", f"/api/v1/runs/{self.id}/checkpoint", body
        )

    def finish(self, status: str = "completed") -> dict[str, Any]:
        return self.client._request(
            "POST", f"/api/v1/runs/{self.id}/finish", {"status": status}
        )

    @contextmanager
    def step(
        self,
        node_name: str,
        event_type: str = "action",
        payload: dict[str, Any] | None = None,
        *,
        step_id: int | None = None,
    ) -> Iterator[dict[str, Any]]:
        """可选糖：自动发 action + observation/error。

        用法：
            with run.step("Tool:search", step_id=2) as s:
                s["result"] = search(...)
        """
        started = time.time()
        action = self.event(
            node_name, event_type, f"开始执行 {node_name}", step_id=step_id, payload=payload
        )
        info: dict[str, Any] = {"event": action, "result": None}
        try:
            yield info
        except Exception as exc:
            self.event(
                node_name,
                "error",
                repr(exc),
                step_id=step_id,
                parent_seq=action["seq"],
                status="error",
            )
            raise
        else:
            self.event(
                node_name,
                "observation",
                f"完成，用时 {time.time() - started:.2f}s",
                step_id=step_id,
                parent_seq=action["seq"],
                payload={"result": info["result"]},
            )


__all__ = [
    "CallbackVerificationError",
    "Client",
    "Run",
    "TimeMachineError",
    "verify_callback",
]
