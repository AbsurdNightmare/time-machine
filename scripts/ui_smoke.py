#!/usr/bin/env python3
"""浏览器 UI 冒烟测试：真实启动 Go 后端、FastAPI 参考 Agent、Next 前端，
用 Playwright + 本机 Edge 完成列表页、fork 恢复面板、确认框、fork 子 run、
Replay 警告和“实际恢复点早于所选步”的界面验证，并抽查七条界面设计法则，保存截图。

依赖：
    python -m pip install playwright
    # 使用本机 Edge（channel="msedge"），不需要 playwright install chromium

用法（先构建前端）：
    npm.cmd run build              # 在 frontend/ 下
    python scripts/ui_smoke.py
"""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import time
import traceback
from datetime import datetime
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(Path(__file__).resolve().parent))
sys.path.insert(0, str(ROOT / "sdks" / "python"))

import verify_e2e as e2e  # noqa: E402
from playwright.sync_api import Page, sync_playwright  # noqa: E402
from timemachine import Client  # noqa: E402

WORK = ROOT / ".e2e" / "ui"
AGENT_STATE = WORK / "agent-state"
LOG_DIR = WORK / "logs"
DB_PATH = WORK / "ui.db"
IMAGES = ROOT / "docs" / "images"
REPORT = ROOT / "docs" / "UI_EVIDENCE.md"
CHECKS: list[dict[str, Any]] = []
SHOTS: list[dict[str, str]] = []
INFO: dict[str, Any] = {}
EMOJI_RANGES = ((0x1F000, 0x1FAFF), (0x2600, 0x27BF))
FORBIDDEN_UI_TEXT = (
    "POST /api/v1/runs",
    "React Flow",
    "Next.js",
    "BFF",
    "赋能",
    "释放潜能",
    "指挥中心",
)


def check(name: str, condition: bool, detail: str = "") -> None:
    entry = {"name": name, "passed": bool(condition), "detail": detail}
    CHECKS.append(entry)
    print(("PASS " if condition else "FAIL ") + name + (f" — {detail}" if detail else ""))
    if not condition:
        raise AssertionError(name + (f": {detail}" if detail else ""))


def poll_run(client: Client, run_id: str, timeout: float = 45.0) -> dict[str, Any]:
    deadline = time.time() + timeout
    last: dict[str, Any] | None = None
    while time.time() < deadline:
        last = client.get_run(run_id)
        if last.get("status") in {"completed", "failed", "canceled"}:
            return last
        time.sleep(0.25)
    raise AssertionError(f"run {run_id} did not reach a terminal state; last={last}")


def click_step(page: Page, step: int, minimum_nodes: int) -> None:
    page.wait_for_function(
        "(n) => document.querySelectorAll('.react-flow__node').length >= n",
        arg=minimum_nodes,
        timeout=30000,
    )
    node = page.locator(".react-flow__node", has_text=re.compile(rf"step\s+{step}(?!\d)")).first
    node.wait_for(state="visible", timeout=15000)
    node.click()
    page.wait_for_timeout(350)


def has_emoji(text: str) -> bool:
    return any(low <= ord(ch) <= high for ch in text for low, high in EMOJI_RANGES)


def decoration_offenders(page: Page) -> list[str]:
    """Return visible elements carrying shadows, gradients, blur or animation."""
    return page.evaluate(
        """() => {
            const out = [];
            for (const el of document.querySelectorAll('body, body *')) {
                const cs = getComputedStyle(el);
                if (cs.display === 'none' || cs.visibility === 'hidden') continue;
                if (el.closest('.react-flow__edge.animated')) continue;
                const reasons = [];
                if (cs.boxShadow !== 'none') reasons.push('boxShadow=' + cs.boxShadow);
                if (cs.backgroundImage !== 'none') reasons.push('backgroundImage=' + cs.backgroundImage);
                if (cs.filter !== 'none') reasons.push('filter=' + cs.filter);
                if (cs.backdropFilter !== 'none') reasons.push('backdropFilter=' + cs.backdropFilter);
                if (cs.animationName !== 'none') reasons.push('animation=' + cs.animationName);
                if (!reasons.length) continue;
                const cls = (el.getAttribute('class') || '').slice(0, 80);
                out.push(el.tagName.toLowerCase() + (cls ? '.' + cls : '') + ': ' + reasons.join(', '));
            }
            return out.slice(0, 8);
        }"""
    )


def shot(page: Page, name: str, caption: str) -> None:
    page.wait_for_timeout(500)
    IMAGES.mkdir(parents=True, exist_ok=True)
    target = IMAGES / name
    page.screenshot(path=str(target), full_page=True)
    SHOTS.append({"name": name, "caption": caption})


def start_agent_run(agent_url: str, query: str, incident_id: str, resume_mode: str) -> str:
    status, _, raw = e2e.request(
        f"{agent_url}/run",
        method="POST",
        body={"query": query, "incident_id": incident_id, "resume_mode": resume_mode},
    )
    check(
        f"参考 Agent 启动 {incident_id}（{resume_mode}）",
        status == 200 and bool(json_body(raw).get("run_id")),
        f"HTTP {status}",
    )
    return str(json_body(raw)["run_id"])


def json_body(raw: bytes) -> Any:
    return json.loads(raw.decode("utf-8")) if raw else None


def write_report(passed: bool, failure: str) -> None:
    lines = [
        "# 浏览器 UI 冒烟测试证据",
        "",
        f"- 完成时间：{datetime.now().astimezone().isoformat(timespec='seconds')}",
        f"- 结果：{'通过' if passed else '失败'}（{sum(1 for c in CHECKS if c['passed'])}/{len(CHECKS)} 项检查）",
        f"- 浏览器：{INFO.get('browser', '未启动')}",
        "- 方式：Playwright 驱动本机 Edge（headless），真实启动 Go 后端、FastAPI 参考 Agent 和 Next 生产构建。",
        "",
        "复现：",
        "",
        "```powershell",
        "npm.cmd run build --prefix frontend",
        "python scripts/ui_smoke.py",
        "```",
        "",
        "## 检查项",
        "",
    ]
    for entry in CHECKS:
        icon = "PASS" if entry["passed"] else "FAIL"
        suffix = f" — {entry['detail']}" if entry["detail"] else ""
        lines.append(f"- **{icon}** {entry['name']}{suffix}")
    if SHOTS:
        lines += ["", "## 截图", ""]
        for item in SHOTS:
            lines += [
                f"### {item['caption']}",
                "",
                f"![{item['caption']}](images/{item['name']})",
                "",
            ]
    if failure:
        lines += ["", "## 失败现场", "", "```", failure[-6000:], "```"]
    lines += [
        "",
        "## 覆盖范围与边界",
        "",
        "- 覆盖：首页列表、工作台图节点选择、fork-info 实际恢复点、副作用确认、不可 fork 前置禁用、fork 子 run 跳转与完成状态、override 生效结果、Replay 提示与二次确认、无对应 checkpoint 时回退到更早 checkpoint 的提示；并抽查界面设计法则：无 Emoji 图标、无无动机的阴影/渐变/模糊/动画、状态为无底色纯文字、不暴露技术栈/API、无营销文案、选中节点仅用边框、无点阵背景与 React Flow 归属文字。",
        "- 不覆盖：像素级视觉回归、不同浏览器/分辨率兼容性、键盘无障碍细节、移动端布局、并发点击与网络抖动下的 UI 行为。",
        "- 这些检查依赖真实后端/BFF/Agent，因此也覆盖了服务端返回结构和前端展示之间的一致性。",
    ]
    REPORT.write_text("\n".join(lines) + "\n", encoding="utf-8")


def main() -> int:
    passed = False
    failure = ""
    WORK.mkdir(parents=True, exist_ok=True)
    LOG_DIR.mkdir(parents=True, exist_ok=True)
    shutil.rmtree(AGENT_STATE, ignore_errors=True)
    for suffix in ("", "-wal", "-shm"):
        path = Path(str(DB_PATH) + suffix)
        if path.exists():
            path.unlink()
    REPORT.unlink(missing_ok=True)

    if not (e2e.FRONTEND / ".next" / "BUILD_ID").exists():
        print("前端还没有生产构建，请先在 frontend/ 运行 npm.cmd run build", file=sys.stderr)
        return 2
    next_bin = e2e.FRONTEND / "node_modules" / "next" / "dist" / "bin" / "next"
    if not next_bin.exists():
        print(f"找不到 Next CLI: {next_bin}", file=sys.stderr)
        return 2

    env = os.environ.copy()
    env.setdefault("GOCACHE", str(ROOT / ".gocache"))
    backend_bin = WORK / ("time-machine-ui.exe" if os.name == "nt" else "time-machine-ui")
    print("building backend ...")
    subprocess.run(
        ["go", "build", "-o", str(backend_bin), "."],
        cwd=str(e2e.BACKEND),
        env=env,
        check=True,
    )

    backend_port = e2e.free_port()
    agent_port = e2e.free_port()
    frontend_port = e2e.free_port()
    backend_url = f"http://127.0.0.1:{backend_port}"
    agent_url = f"http://127.0.0.1:{agent_port}"
    frontend_url = f"http://127.0.0.1:{frontend_port}"
    api_key = os.urandom(16).hex()
    read_key = os.urandom(16).hex()
    callback_secret = os.urandom(16).hex()
    encryption_key = os.urandom(16).hex()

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
    backend_entry = e2e.start_process(
        "ui-backend", [str(backend_bin)], e2e.BACKEND, backend_env, LOG_DIR / "backend.log"
    )
    agent_entry = e2e.start_process(
        "ui-agent", [sys.executable, str(e2e.AGENT_MAIN)], ROOT, agent_env, LOG_DIR / "agent.log"
    )
    frontend_entry = e2e.start_process(
        "ui-frontend",
        ["node", str(next_bin), "start", "-p", str(frontend_port)],
        e2e.FRONTEND,
        frontend_env,
        LOG_DIR / "frontend.log",
    )
    client = Client(backend_url, api_key)
    try:
        e2e.wait_http(f"{backend_url}/healthz", "backend", backend_entry)
        e2e.wait_http(f"{agent_url}/health", "agent", agent_entry)
        e2e.wait_http(f"{frontend_url}/", "frontend", frontend_entry, timeout=60)

        primary_id = start_agent_run(
            agent_url,
            "结账服务在高峰期返回 502，请排查并给出处置建议",
            "INC-UI-001",
            "resume",
        )
        primary = poll_run(client, primary_id)
        check("主 run 完成", primary.get("status") == "completed", str(primary.get("status")))

        with sync_playwright() as p:
            browser = p.chromium.launch(channel="msedge", headless=True)
            INFO["browser"] = f"Edge {browser.version} (Playwright headless)"
            page = browser.new_page(viewport={"width": 1600, "height": 1000})
            page.set_default_timeout(15000)

            # ---- 首页 -----
            page.goto(f"{frontend_url}/", wait_until="domcontentloaded")
            page.get_by_text("参考 Agent: INC-UI-001").wait_for(timeout=30000)
            check("首页列出参考 Agent 的运行", page.get_by_text("参考 Agent: INC-UI-001").is_visible())
            title = page.locator("h1").inner_text().strip()
            chrome_texts = [title] + [text.strip() for text in page.locator("button").all_inner_texts()]
            check(
                "首页标题与按钮不使用 Emoji 图标",
                all(not has_emoji(text) for text in chrome_texts),
                repr(chrome_texts),
            )
            home_text = page.locator("body").inner_text()
            leaks = [word for word in FORBIDDEN_UI_TEXT if word in home_text]
            check(
                "首页不展示技术栈/API 地址或营销文案",
                not leaks,
                f"命中={leaks}" if leaks else "",
            )
            offenders = decoration_offenders(page)
            check(
                "首页无无动机的阴影/渐变/模糊/动画",
                not offenders,
                "；".join(offenders),
            )
            status_style = page.get_by_text("completed", exact=True).first.evaluate(
                """(el) => {
                    const cs = getComputedStyle(el);
                    return {background: cs.backgroundColor, radius: cs.borderRadius, border: cs.borderTopWidth};
                }"""
            )
            check(
                "状态以无底色纯文字展示，不使用彩色胶囊",
                status_style["background"] in ("rgba(0, 0, 0, 0)", "transparent")
                and status_style["radius"] == "0px"
                and status_style["border"] == "0px",
                json.dumps(status_style),
            )
            shot(page, "ui-01-home.png", "首页运行列表")

            # ---- 打开 run：从首页点击进入 -----
            page.get_by_role("link", name=re.compile("参考 Agent: INC-UI-001")).click()
            page.wait_for_url(re.compile(rf".*/runs/{primary_id}$"), timeout=20000)
            page.locator(".react-flow__node").first.wait_for(timeout=30000)
            check("首页链接可进入工作台", primary_id in page.url)
            check(
                "工作台显示参考 Agent 类型与版本",
                page.locator("aside").get_by_text("reference-resumable-agent").is_visible()
                and page.locator("aside").get_by_text("tm-reference-agent-2.0.0").is_visible(),
            )

            # ---- 选 step 6：实际恢复点 + 副作用确认 -----
            click_step(page, 6, 11)
            aside = page.locator("aside")
            aside.get_by_text("Resume 分叉：实际从 checkpoint 第 6 步恢复并重做").wait_for()
            check(
                "面板展示实际恢复点为第 6 步",
                aside.get_by_text("Resume 分叉：实际从 checkpoint 第 6 步恢复并重做").is_visible(),
            )
            workspace_text = page.locator("body").inner_text()
            workspace_leaks = [word for word in FORBIDDEN_UI_TEXT if word in workspace_text]
            check(
                "工作台不展示技术栈/API 地址或营销文案",
                not workspace_leaks,
                f"命中={workspace_leaks}" if workspace_leaks else "",
            )
            aside_style = aside.evaluate(
                """(el) => {
                    const cs = getComputedStyle(el);
                    return {shadow: cs.boxShadow, backgroundImage: cs.backgroundImage};
                }"""
            )
            check(
                "侧栏仅用 1px 分割线分层，无阴影或渐变",
                aside_style["shadow"] == "none" and aside_style["backgroundImage"] == "none",
                json.dumps(aside_style),
            )
            selected = page.locator(".react-flow__node.selected")
            selected_style = (
                selected.first.evaluate(
                    """(el) => {
                        const cs = getComputedStyle(el);
                        return {shadow: cs.boxShadow, borderWidth: cs.borderTopWidth, backgroundImage: cs.backgroundImage};
                    }"""
                )
                if selected.count()
                else {}
            )
            check(
                "选中节点仅靠 2px 边框表达状态，无发光阴影",
                selected.count() == 1
                and selected_style["shadow"] == "none"
                and selected_style["borderWidth"] == "2px"
                and selected_style["backgroundImage"] == "none",
                json.dumps(selected_style),
            )
            check("画布不显示点阵背景", page.locator(".react-flow__background").count() == 0)
            check(
                "画布不显示 React Flow 技术框架归属文字",
                page.locator(".react-flow__attribution").count() == 0,
            )
            workspace_offenders = decoration_offenders(page)
            check(
                "工作台无无动机的阴影/渐变/模糊/动画",
                not workspace_offenders,
                "；".join(workspace_offenders),
            )
            check(
                "面板展示不可逆副作用声明",
                aside.get_by_text("副作用声明：不可逆（重试可能重复执行）").is_visible(),
            )
            aside.get_by_text("我确认：本次分叉可能重复执行不可逆副作用").wait_for()
            button = aside.locator("button", has_text="从第 6 步重做（分叉）")
            button.wait_for()
            check("未确认副作用时 fork 按钮禁用", button.is_disabled())
            textarea = aside.locator("textarea")
            override_text = "只告警，不要重启"
            textarea.fill(override_text)
            aside.locator('input[type="checkbox"]').check()
            check("勾选确认后 fork 按钮启用", button.is_enabled())
            shot(page, "ui-02-fork-confirmation.png", "已勾选副作用确认并填写覆盖指令")

            # ---- 点击 fork，跳转到子 run -----
            old_path = page.evaluate("() => location.pathname")
            button.click()
            page.wait_for_function(
                "(old) => location.pathname !== old", arg=old_path, timeout=20000
            )
            child_id = page.url.split("?")[0].rstrip("/").rsplit("/", 1)[-1]
            check("点击 fork 后跳转到新子 run", child_id != primary_id, child_id)
            aside = page.locator("aside")
            aside.get_by_text("completed", exact=True).wait_for(timeout=30000)
            page.wait_for_function(
                "() => document.querySelectorAll('.react-flow__node').length >= 12",
                timeout=30000,
            )
            check("子 run 状态显示为 completed", aside.get_by_text("completed", exact=True).is_visible())
            check("子 run 显示类型 fork", aside.get_by_text("类型: fork").is_visible())
            check("子 run 显示选择重做步", aside.get_by_text("选择重做: 第 6 步").is_visible())
            check(
                "子 run 显示实际分叉点第 6 步",
                aside.get_by_text("实际分叉点: 第 6 步（checkpoint）").is_visible(),
            )
            check("子 run 显示本次干预", aside.get_by_text(override_text, exact=False).first.is_visible())
            check(
                "子 run 图中包含 override 后生效的 notify_only 动作",
                page.locator(".react-flow__node", has_text="notify_only").count() > 0,
            )
            shot(page, "ui-03-child-completed.png", "fork 子 run 完成：override 生效为 notify_only")

            child = client.get_run(child_id)
            check("子 run 持久化了 fork 元数据", child.get("kind") == "fork" and child.get("fork_from_step") == 6 and child.get("checkpoint_step") == 6, f"kind={child.get('kind')} from={child.get('fork_from_step')} checkpoint={child.get('checkpoint_step')}")
            check("子 run 持久化了覆盖指令", child.get("override") == override_text, str(child.get("override")))
            child_events = client.list_events(child_id)
            action_types = [
                ((event.get("payload") or {}).get("action") or {}).get("type")
                for event in child_events
                if event.get("step_id") == 6
            ]
            check("子 run 的第 6 步动作在服务端为 notify_only", "notify_only" in action_types, str(action_types))

            # ---- Replay 模式：警告 + 确认 -----
            replay_id = start_agent_run(
                agent_url, "支付服务延迟升高，请排查", "INC-UI-REPLAY", "replay"
            )
            poll_run(client, replay_id)
            page.goto(f"{frontend_url}/runs/{replay_id}", wait_until="domcontentloaded")
            page.locator(".react-flow__node").first.wait_for(timeout=30000)
            check(
                "replay run 显示恢复模式",
                page.locator("aside").get_by_text("replay（用录制前缀重放）").is_visible(),
            )
            click_step(page, 6, 11)
            aside = page.locator("aside")
            aside.get_by_text("Replay 分叉：从第 6 步继续").wait_for()
            check("Replay 面板展示分叉步", aside.get_by_text("Replay 分叉：从第 6 步继续").is_visible())
            check(
                "Replay 面板展示重复副作用警告",
                aside.get_by_text("Replay 会重新执行第 6 步及之后的逻辑，可能重复外部副作用，请确认后再分叉。").is_visible(),
            )
            replay_button = aside.locator("button", has_text="从第 6 步重放并分叉")
            replay_button.wait_for()
            check("Replay 未确认时按钮禁用", replay_button.is_disabled())
            check("Replay 复选框仍需要用户确认", aside.locator('input[type="checkbox"]').count() == 1)
            shot(page, "ui-04-replay-warning.png", "Replay 模式显示重新执行警告与确认框")

            # ---- 实际恢复点早于所选步的合成 run -----
            fallback = client.start_run(
                "ui-fixture",
                "UI fallback fixture",
                title="UI 回退点验证",
                resume_url=f"{agent_url}/resume",
                resume_mode="resume",
                agent_version="ui-fixture-1",
            )
            fallback.event("Planner", "thought", "步骤 1：准备", step_id=1)
            fallback.checkpoint(
                1,
                {"messages": ["step 1"]},
                forkable=True,
                side_effects="none",
                agent_version="ui-fixture-1",
                schema_version=1,
            )
            fallback.event("Tool", "action", "步骤 2：调用工具", step_id=2)
            fallback.checkpoint(
                2,
                {"messages": ["step 1", "step 2"]},
                forkable=True,
                side_effects="none",
                agent_version="ui-fixture-1",
                schema_version=1,
            )
            fallback.event("Analyzer", "thought", "步骤 3：没有 checkpoint", step_id=3)
            fallback.finish("completed")

            page.goto(f"{frontend_url}/runs/{fallback.id}", wait_until="domcontentloaded")
            page.locator(".react-flow__node").first.wait_for(timeout=30000)
            click_step(page, 3, 3)
            aside = page.locator("aside")
            aside.get_by_text("第 3 步没有 checkpoint，实际恢复点更早；第 2–3 步之间的副作用可能重复。").wait_for()
            check(
                "面板提示所选步没有 checkpoint 并揭露回退风险",
                aside.get_by_text("第 3 步没有 checkpoint，实际恢复点更早；第 2–3 步之间的副作用可能重复。").is_visible(),
            )
            fallback_button = aside.locator("button", has_text="从第 2 步重做（分叉）")
            fallback_button.wait_for()
            check("按钮文案使用实际恢复点第 2 步而不是所选第 3 步", fallback_button.is_visible())
            check(
                "面板说明实际从第 2 步 checkpoint 重做",
                aside.get_by_text("Resume 分叉：实际从 checkpoint 第 2 步恢复并重做").is_visible(),
            )
            check("side_effects=none 时不显示多余确认框", aside.locator('input[type="checkbox"]').count() == 0)
            shot(page, "ui-05-fork-fallback.png", "所选第 3 步无 checkpoint：实际恢复点第 2 步的提示")

            browser.close()
        passed = True
    except Exception as exc:  # noqa: BLE001
        failure = f"{type(exc).__name__}: {exc}\n\n{traceback.format_exc()}"
        print(f"FAILED: {exc}", file=sys.stderr)
        for entry in e2e.STARTED:
            print(f"--- {entry['name']} log tail ---", file=sys.stderr)
            print(e2e.tail(entry["log"], 2500), file=sys.stderr)
    finally:
        e2e.stop_all()
        write_report(passed, failure)
        print(f"report: {REPORT}")
    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
