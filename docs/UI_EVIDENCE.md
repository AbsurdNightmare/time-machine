# 浏览器 UI 冒烟测试证据

- 完成时间：2026-12-17T21:19:49+08:00
- 结果：通过（39/39 项检查）
- 浏览器：Edge 159.0.4402.55 (Playwright headless)
- 方式：Playwright 驱动本机 Edge（headless），真实启动 Go 后端、FastAPI 参考 Agent 和 Next 生产构建。

复现：

```powershell
npm.cmd run build --prefix frontend
python scripts/ui_smoke.py
```

## 检查项

- **PASS** 参考 Agent 启动 INC-UI-001（resume） — HTTP 200
- **PASS** 主 run 完成 — completed
- **PASS** 首页列出参考 Agent 的运行
- **PASS** 首页标题与按钮不使用 Emoji 图标 — ['Time Machine', '刷新列表', '运行示例']
- **PASS** 首页不展示技术栈/API 地址或营销文案
- **PASS** 首页无无动机的阴影/渐变/模糊/动画
- **PASS** 状态以无底色纯文字展示，不使用彩色胶囊 — {"background": "rgba(0, 0, 0, 0)", "radius": "0px", "border": "0px"}
- **PASS** 首页链接可进入工作台
- **PASS** 工作台显示参考 Agent 类型与版本
- **PASS** 面板展示实际恢复点为第 6 步
- **PASS** 工作台不展示技术栈/API 地址或营销文案
- **PASS** 侧栏仅用 1px 分割线分层，无阴影或渐变 — {"shadow": "none", "backgroundImage": "none"}
- **PASS** 选中节点仅靠 2px 边框表达状态，无发光阴影 — {"shadow": "none", "borderWidth": "2px", "backgroundImage": "none"}
- **PASS** 画布不显示点阵背景
- **PASS** 画布不显示 React Flow 技术框架归属文字
- **PASS** 工作台无无动机的阴影/渐变/模糊/动画
- **PASS** 面板展示不可逆副作用声明
- **PASS** 未确认副作用时 fork 按钮禁用
- **PASS** 勾选确认后 fork 按钮启用
- **PASS** 点击 fork 后跳转到新子 run — run_f06d66dc3b206dba8f2e00e5
- **PASS** 子 run 状态显示为 completed
- **PASS** 子 run 显示类型 fork
- **PASS** 子 run 显示选择重做步
- **PASS** 子 run 显示实际分叉点第 6 步
- **PASS** 子 run 显示本次干预
- **PASS** 子 run 图中包含 override 后生效的 notify_only 动作
- **PASS** 子 run 持久化了 fork 元数据 — kind=fork from=6 checkpoint=6
- **PASS** 子 run 持久化了覆盖指令 — 只告警，不要重启
- **PASS** 子 run 的第 6 步动作在服务端为 notify_only — [None, 'notify_only', None]
- **PASS** 参考 Agent 启动 INC-UI-REPLAY（replay） — HTTP 200
- **PASS** replay run 显示恢复模式
- **PASS** Replay 面板展示分叉步
- **PASS** Replay 面板展示重复副作用警告
- **PASS** Replay 未确认时按钮禁用
- **PASS** Replay 复选框仍需要用户确认
- **PASS** 面板提示所选步没有 checkpoint 并揭露回退风险
- **PASS** 按钮文案使用实际恢复点第 2 步而不是所选第 3 步
- **PASS** 面板说明实际从第 2 步 checkpoint 重做
- **PASS** side_effects=none 时不显示多余确认框

## 截图

### 首页运行列表

![首页运行列表](images/ui-01-home.png)

### 已勾选副作用确认并填写覆盖指令

![已勾选副作用确认并填写覆盖指令](images/ui-02-fork-confirmation.png)

### fork 子 run 完成：override 生效为 notify_only

![fork 子 run 完成：override 生效为 notify_only](images/ui-03-child-completed.png)

### Replay 模式显示重新执行警告与确认框

![Replay 模式显示重新执行警告与确认框](images/ui-04-replay-warning.png)

### 所选第 3 步无 checkpoint：实际恢复点第 2 步的提示

![所选第 3 步无 checkpoint：实际恢复点第 2 步的提示](images/ui-05-fork-fallback.png)


## 覆盖范围与边界

- 覆盖：首页列表、工作台图节点选择、fork-info 实际恢复点、副作用确认、不可 fork 前置禁用、fork 子 run 跳转与完成状态、override 生效结果、Replay 提示与二次确认、无对应 checkpoint 时回退到更早 checkpoint 的提示；并抽查界面设计法则：无 Emoji 图标、无无动机的阴影/渐变/模糊/动画、状态为无底色纯文字、不暴露技术栈/API、无营销文案、选中节点仅用边框、无点阵背景与 React Flow 归属文字。
- 不覆盖：像素级视觉回归、不同浏览器/分辨率兼容性、键盘无障碍细节、移动端布局、并发点击与网络抖动下的 UI 行为。
- 这些检查依赖真实后端/BFF/Agent，因此也覆盖了服务端返回结构和前端展示之间的一致性。
