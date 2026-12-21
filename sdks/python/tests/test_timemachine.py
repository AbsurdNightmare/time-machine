from __future__ import annotations

import hashlib
import hmac
import json
import threading
import time
import unittest
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

from timemachine import (
    CallbackVerificationError,
    Client,
    TimeMachineError,
    verify_callback,
)


def sign(secret: str, timestamp: str, body: bytes) -> str:
    digest = hmac.new(
        secret.encode("utf-8"), timestamp.encode("ascii") + b"." + body, hashlib.sha256
    ).hexdigest()
    return "sha256=" + digest


class _Handler(BaseHTTPRequestHandler):
    logic: Any = None

    def _handle(self, method: str) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b""
        status, payload = type(self).logic(method, self.path, raw, self.headers)
        data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self) -> None:  # noqa: N802
        self._handle("GET")

    def do_POST(self) -> None:  # noqa: N802
        self._handle("POST")

    def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
        return


@contextmanager
def serve(logic: Any):
    handler = type("TestHandler", (_Handler,), {"logic": staticmethod(logic)})
    server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield f"http://127.0.0.1:{server.server_address[1]}"
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


class CallbackVerificationTest(unittest.TestCase):
    def setUp(self) -> None:
        self.body = b'{"event":"run.forked","state":{"n":1},"text":"\xe4\xb8\xad\xe6\x96\x87"}'
        self.timestamp = str(int(time.time()))
        self.headers = {
            "X-TM-Timestamp": self.timestamp,
            "X-TM-Signature": sign("top-secret", self.timestamp, self.body),
        }

    def test_valid_signature_and_case_insensitive_headers(self) -> None:
        verify_callback("top-secret", self.headers, self.body)
        lower = {k.lower(): v for k, v in self.headers.items()}
        verify_callback("top-secret", lower, self.body)

    def test_tampered_body_is_rejected(self) -> None:
        with self.assertRaises(CallbackVerificationError):
            verify_callback("top-secret", self.headers, self.body + b" ")

    def test_wrong_secret_is_rejected(self) -> None:
        with self.assertRaises(CallbackVerificationError):
            verify_callback("other-secret", self.headers, self.body)

    def test_stale_timestamp_is_rejected(self) -> None:
        old = str(int(time.time()) - 301)
        headers = {
            "X-TM-Timestamp": old,
            "X-TM-Signature": sign("top-secret", old, self.body),
        }
        with self.assertRaises(CallbackVerificationError):
            verify_callback("top-secret", headers, self.body)

    def test_missing_headers_are_rejected(self) -> None:
        with self.assertRaises(CallbackVerificationError):
            verify_callback("top-secret", {}, self.body)


class ClientTest(unittest.TestCase):
    def test_retries_on_5xx_then_succeeds(self) -> None:
        calls = {"n": 0}

        def logic(method: str, path: str, raw: bytes, headers: Any):
            calls["n"] += 1
            if calls["n"] == 1:
                return 500, {"error": {"code": "temporary", "message": "try again"}}
            return 200, {"id": "abc", "status": "completed"}

        with serve(logic) as base_url:
            client = Client(base_url, "key", retries=2, retry_backoff=0)
            run = client.get_run("abc")
        self.assertEqual(run["status"], "completed")
        self.assertEqual(calls["n"], 2)

    def test_4xx_is_not_retried_and_keeps_code(self) -> None:
        calls = {"n": 0}

        def logic(method: str, path: str, raw: bytes, headers: Any):
            calls["n"] += 1
            return 404, {"error": {"code": "not_found", "message": "gone"}}

        with serve(logic) as base_url:
            client = Client(base_url, "key", retries=2, retry_backoff=0)
            with self.assertRaises(TimeMachineError) as caught:
                client.get_run("abc")
        self.assertEqual(caught.exception.status, 404)
        self.assertEqual(caught.exception.code, "not_found")
        self.assertEqual(calls["n"], 1)

    def test_fork_and_start_run_include_idempotency_keys(self) -> None:
        bodies: list[dict[str, Any]] = []

        def logic(method: str, path: str, raw: bytes, headers: Any):
            bodies.append(json.loads(raw.decode("utf-8")) if raw else {})
            if path == "/api/v1/runs/abc/fork":
                return 201, {"id": "child"}
            return 200, {"id": "root", "status": "running"}

        with serve(logic) as base_url:
            client = Client(base_url, "key", retries=0)
            child = client.fork_run("abc", 3, override="只告警", allow_side_effects=True)
            root = client.start_run("agent", "hello")
        self.assertEqual(child.id, "child")
        self.assertEqual(root.id, "root")
        fork_body, start_body = bodies
        self.assertEqual(fork_body["from_step"], 3)
        self.assertEqual(fork_body["override"], "只告警")
        self.assertTrue(fork_body["allow_side_effects"])
        self.assertRegex(fork_body["idempotency_key"], r"^[0-9a-f]{32}$")
        self.assertRegex(start_body["idempotency_key"], r"^[0-9a-f]{32}$")


if __name__ == "__main__":
    unittest.main()
