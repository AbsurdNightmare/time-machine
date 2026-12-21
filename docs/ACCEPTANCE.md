# 验收报告

- 验证日期：2026-12-17
- 范围：把审查中提出的 fork 契约、可靠性、安全、前端交互、Python SDK/参考 Agent、测试和文档修改全部落地，并按七条「电影导演法则」整改界面。
- 结论：**后端、Python SDK、前端构建、端到端脚本、浏览器 UI 冒烟全部通过**；单租户、回调响应丢失等产品边界在最后一节列明。
- 原始记录：[`docs/E2E_EVIDENCE.md`](E2E_EVIDENCE.md)、[`docs/UI_EVIDENCE.md`](UI_EVIDENCE.md)；设计约束与实现对应见 [`docs/UI_DESIGN_RULES.md`](UI_DESIGN_RULES.md)。

## 1. 修改与证据对照

| 审查中提出的问题 | 落地内容 | 验证证据 |
| --- | --- | --- |
| fork 语义没有正式契约，UI 说“从第 N 步”但实际可能从更早的 checkpoint 恢复 | 新增 [`docs/FORK_CONTRACT.md`](FORK_CONTRACT.md)，定义 step boundary、effective fork step、resume/replay、checkpoint 元数据、回调、错误码和 Agent 义务；README 重写 | 契约文档 + E2E 中 `fork-info` 暴露 `requested_from_step`/`fork_from_step` |
| 找不到 checkpoint 时静默从第 1 步重跑 | `handleFork` 和 `store.ForkRun` 返回 `checkpoint_not_found`；`ForkRun` 只在事务内找到 checkpoint 时创建子 run | `TestForkRejectsMissingCheckpointAndReplayWorks`、`TestForkRunRequiresCheckpoint` |
| 父 run 运行中也能 fork，fork 点记录不清晰 | 只允许终态父 run（`run_not_terminal`）；子 run 保存 `fork_from_step`、`fork_requested_step`、`checkpoint_step`、`agent_version`、`kind` | API/store 测试；`TestResumeForkCheckpointContract` |
| replay 名义上“重放”，实际不复制任何历史，语义不清 | replay 改为“复制 `step_id < N` 的前缀 + Agent 从 `N` 重新执行”；不带 checkpoint，回调带 `replay_from_step`；README/契约更新 | `TestForkRejectsMissingCheckpointAndReplayWorks`、E2E 中 replay 前缀/步骤检查 |
| 不可逆副作用和 replay 没有安全闸门 | checkpoint 增加 `forkable`、`side_effects`；`irreversible` 和 replay 都要求 `allow_side_effects=true`；fork-info 给出 `requires_confirmation` | `TestForkRunRejectsUnconfirmedSideEffects`、`TestResumeForkCheckpointContract`、E2E 两条 409 检查 |
| Agent 版本/状态 schema 无标识 | run 增加 `agent_version`，checkpoint 元数据增加 `agent_version`、`schema_version`；参考 Agent 恢复时校验并拒绝不兼容版本 | 模型/API/store 实现；参考 Agent `/resume` 校验逻辑 |
| 读接口公开、浏览器直连后端暴露 Key | 新增 `TM_READ_KEY`；新增 Next 同源 BFF 读代理 `/api/proxy/[...path]`、demo 代理和 fork 代理，浏览器只访问 BFF | `TestReadAuth`；E2E 中匿名 401、Read Key 200、BFF 代理、白名单 404、SSE 代理 |
| fork 回调无来源校验 | 回调携带 `X-TM-Timestamp`、`X-TM-Signature: sha256=...`（对 `<timestamp>.<raw body>` 做 HMAC-SHA256）、`X-TM-Idempotency-Key`；SDK 提供 `verify_callback`；参考 Agent 校验失败返回 401 | Python `CallbackVerificationTest` 5 项；E2E“Agent 拒绝无签名回调” |
| 创建/fork/事件/finish 重试产生重复数据或状态 | create/fork 支持 `idempotency_key`；事件支持 `client_event_id`；重复事件在终态后仍可确认；finish 同状态幂等；事件 step 单调校验；终态拒绝新事件 | API `TestCreateRunValidationAndIdempotency`、`TestEventsIdempotencyStepOrderAndTerminal`；store `TestRunCreateIdempotent` 等；E2E fork 幂等重试 |
| 回调失败时 Agent 已运行但平台立即失败 | 回调最多重试 3 次（网络错误/408/425/429/5xx，退避 0.5s/1s），非 2xx 不重试；最终失败标 failed 并写 `Platform / error`；Agent 用子 `run_id` 去重 | `TestForkCallbackRetryAndFailure` |
| 敏感内容明文落库 | 可选 `TM_ENCRYPTION_KEY`，对 run `input`/`metadata`/`override`、事件 `content`/`payload`、checkpoint `state` 做 AES-256-GCM 加密（`enc:v1:`） | `TestEncryptionRoundTripAndPlaintextCompat`；E2E 校验事件/checkpoint 为 `enc:v1:` |
| 前端 fork 面板忽略 `can_fork` 与副作用确认，恢复点展示不真实 | 工作台请求 fork-info；显示实际恢复点/回退提示，禁用不可 fork，`requires_confirmation` 时显示确认框；fork 带 `allow_side_effects` 与幂等键；Replay 显示重新执行警告 | `npm run lint`、`npm run build`；E2E 中 BFF fork-info/fork/幂等头检查；浏览器 UI 冒烟 39 项 |
| 参考 Agent 只是 6 节点玩具 demo | 重写为 8 步 FastAPI Agent：计划、日志、指标、诊断、决策、真实动作（幂等副作用台账）、验证、报告；支持失败注入、resume、replay 状态重建、HMAC 校验、版本校验 | Python 编译通过；E2E 8 步父 run、失败恢复、replay、override 改变动作等检查 |
| 缺测试与验收证据 | 新增 Go API/store 测试、Python SDK 单元测试、Next 构建/lint、E2E 脚本与报告、Playwright UI 冒烟脚本与截图、本验收文档 | 见下面命令与结果 |
| 前端界面含无动机装饰和泄露：标题 Emoji、fuchsia 主色、阴影/点阵、彩色胶囊状态、嵌套卡片、空状态暴露 API、默认 React Flow 归属文字 | 按七条「电影导演法则」重做界面：中性灰白 + 1px 分割线；状态改为无底色 `StatusText`（仅 failed 红色）；画布改为 3 列蛇形顺序布局并隐藏归属文字；补 [`docs/UI_DESIGN_RULES.md`](UI_DESIGN_RULES.md) | `npm run lint`、`npm run build`；UI 冒烟 39 项（新增 10 项设计法则自动检查） |

## 2. 自动化验证结果

### 后端（Go）

在 `backend/` 执行：

```powershell
$env:GOCACHE = "D:\agent\.gocache"
gofmt -w .; go test ./...; go vet ./...
```

结果：

- `backend/internal/api`：`ok`（API 测试 6 个场景：读鉴权、创建幂等、事件幂等/顺序/终态、无 checkpoint/replay、resume 契约、回调重试/失败）
- `backend/internal/store`：`ok`
- `go vet ./...`：退出码 0，无输出
- 另外验证了 gofmt 无残留输出

### Python SDK

在 `sdks/python/` 执行：

```powershell
$env:PYTHONPATH = "D:\agent\time-machine\sdks\python"
python -m unittest discover -s tests -v
```

结果：`Ran 8 tests ... OK`。覆盖回调签名（合法、篡改、过期、缺头、错密钥）、4xx 不重试、5xx 重试后成功、创建/fork 自动幂等键。

### 前端

在 `frontend/` 执行：

```powershell
npm.cmd run lint
npm.cmd run build
```

结果：lint 通过；Next.js 16.4.6 生产构建成功。构建产物路由包含：

- `/`
- `/api/demo/runs`
- `/api/proxy/[...path]`
- `/api/runs/[id]/fork`
- `/runs/[id]`

### 端到端

在仓库根目录执行：

```powershell
npm.cmd run build --prefix frontend
python scripts/verify_e2e.py
```

脚本自动启动：

1. 真实 Go 后端（临时数据库、开启 `TM_ENCRYPTION_KEY`、读 Key、回调 HMAC 密钥）；
2. 真实 FastAPI 参考 Agent（8 步，`PUBLIC_URL` 指向随机端口）；
3. 真实 Next 服务（生产构建产物）。

结果：**40/40 项检查通过**。报告见 [`docs/E2E_EVIDENCE.md`](E2E_EVIDENCE.md)。覆盖路径：

- 读接口鉴权 + BFF 隐藏 Key + BFF 路径白名单 + SSE 历史代理；
- BFF demo 写入与订阅；
- 参考 Agent 8 步运行、checkpoint、finish；
- 静态加密落库；
- resume fork-info 实际恢复点（6）、不可逆副作用确认、未确认 409、幂等重放、前缀只复制 7 条、override 改变动作；
- 失败 run 从 checkpoint 恢复、replay 无 checkpoint 仍运行、replay 前缀复制、replay 必须确认；
- Agent 拒绝无签名回调；
- 事件 seq 不重复与 step 单调。

`verify_e2e.py` 不启动浏览器。点击交互由单独的 Playwright UI 冒烟脚本覆盖（见下一节）。`next start` 会提示 `output: standalone` 配置（当前 E2E 仍可运行）；生产部署应使用 `node .next/standalone/server.js`。

### 浏览器 UI 冒烟

安装 Playwright 后（使用本机 Edge，无需下载 Chromium）：

```powershell
python -m pip install playwright
python scripts/ui_smoke.py
```

结果：**39/39 项检查通过**，浏览器为 Edge 159.0.4402.55（Playwright 1.66.0 headless）。报告和截图见 [`docs/UI_EVIDENCE.md`](UI_EVIDENCE.md)。覆盖：

- 首页运行列表与进入工作台；
- 选择 step 6 后显示实际恢复点、不可逆副作用声明、未确认时按钮禁用；
- 勾选确认、填写覆盖指令后 fork，跳转到子 run；
- 子 run 显示 `fork`、选择步、实际分叉点、覆盖指令，状态 `completed`，服务端第 6 步动作确认为 `notify_only`；
- Replay run 显示恢复模式、Replay 警告和需二次确认的禁用按钮；
- 合成 run 的所选第 3 步没有 checkpoint 时显示“实际恢复点更早”，按钮使用第 2 步，且不显示多余确认框。

### 界面设计法则复核

七条约束及逐条实现/证据对应见 [`docs/UI_DESIGN_RULES.md`](UI_DESIGN_RULES.md)。本次新增的 10 项 UI 冒烟检查覆盖：

- 首页标题与按钮无 Emoji；首页/工作台可见文本不含技术栈、API 地址或营销词；
- 首页、工作台、侧栏的 computed style 中没有无动机的 `box-shadow`、渐变、模糊或动画；
- 状态以无底色、无边框的纯文字显示（`StatusText`，不再使用彩色胶囊）；
- 选中节点仅使用 2px 边框，无发光阴影；画布不渲染点阵背景和 React Flow 归属文字。

自动审计覆盖首页与一个完成态工作台页面；其余状态的视觉回归、Firefox/Safari 和移动端仍依赖人工或后续补充。

## 3. 可复现命令汇总

```powershell
# 后端
cd D:\agent\time-machine\backend
$env:GOCACHE = "D:\agent\.gocache"
gofmt -w .
go test ./...
go vet ./...

# Python SDK
cd D:\agent\time-machine\sdks\python
$env:PYTHONPATH = "D:\agent\time-machine\sdks\python"
python -m unittest discover -s tests -v

# 前端
cd D:\agent\time-machine\frontend
npm.cmd run lint
npm.cmd run build

# 端到端
cd D:\agent\time-machine
python scripts/verify_e2e.py

# 浏览器 UI 冒烟（需要本机 Edge）
python -m pip install playwright
python scripts/ui_smoke.py
```

## 4. 仍未覆盖或仍存在的边界

1. **没有用户登录/租户隔离**：`TM_API_KEY` / `TM_READ_KEY` 是共享密钥；任何能访问网页的人都能通过 BFF 触发 fork 和 demo；公网部署前需要会话鉴权和项目隔离。
2. **回调响应丢失的歧义**：平台在 3 次尝试后仍失败会把子 run 标为 `failed`。即使 Agent 已经实际开始执行，目前也没有自动对账/重开机制；晚到的新事件会被 `run_finished` 拒绝。这是最需要后续补强的可靠性缺口。
3. **只能对终态父 run fork**：不支持对运行中的 run 做一致快照分叉。
4. **版本不匹配由 Agent 拒绝**：平台只记录/回传版本，不会在 fork 前阻止；不提供 `agent_version` 的 Agent 无法被平台强制约束。
5. **静态加密是单密钥、无轮换**：`TM_ENCRYPTION_KEY` 丢失后旧密文不可恢复；开启前已写入的明文行保持明文，目前没有离线重加密工具。
6. **参考 Agent 的进程内状态**：`_ACTIVE`/`_DONE` 去重集合在内存中，重启后依赖平台 run 状态检查；生产 Agent 应持久化回调去重和副作用台账。
7. **单实例假设**：SQLite 单写者、进程内 SSE Hub、进程内限流；多实例部署前需要更换存储/消息总线和限流实现。
8. **浏览器 UI 自动化只覆盖冒烟**：`scripts/ui_smoke.py` 用 Playwright + 本机 Edge 覆盖 39 项交互与设计约束抽查，但不包含像素级视觉回归、Firefox/Safari、移动端和键盘无障碍；这些仍依赖人工或后续补充。
9. **Next standalone 警告**：构建已使用 `output: standalone`，但本地验证脚本仍使用 `next start`；生产需按 Next 文档正确复制 `.next/standalone` 与 `.next/static`、`public`。

## 5. 结论

契约、不可回退语义、副作用确认、读/写鉴权、回调签名、幂等、加密、参考 Agent、SDK、前端 BFF、UI 状态处理与七条界面设计约束均已落地并由自动化测试、端到端脚本和真实浏览器冒烟验证。剩余事项是产品范围明确的单租户限制、回调响应丢失的对账机制以及更完整的视觉回归/多浏览器覆盖，而不是本次修改中未实现的功能。
