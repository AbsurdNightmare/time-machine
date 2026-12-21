# 界面设计约束：七条「电影导演法则」

Time Machine 的前端界面遵循以下七条约束。修改 `frontend/app/` 或 `frontend/components/` 下的界面前，先读本文件；任何新增视觉元素都必须能回答“它表达了什么状态，或引导了哪条视线”这个问题。

| # | 法则 | 实现 | 验证 |
| --- | --- | --- | --- |
| 1 | **动机**：渐变、阴影、模糊、动画若不传达状态变化或引导视线，全部删掉 | 全站只使用灰白底色、1px 分割线与黑色主按钮；删除 `shadow-sm`、节点发光、React Flow 控制条默认阴影；状态反馈只使用边框/文字颜色与失败边动画，并在 `prefers-reduced-motion` 下关闭动画 | `scripts/ui_smoke.py` 对首页和工作台做全页 computed style 审计；首页 0 个违规元素，工作台 0 个违规元素 |
| 2 | **眉标**：禁止在普通标题上方加装饰性斜杠编号 | 页面只有产品名、实际区块名（如“节点详情”“重做第 6 步（Fork）”）与数据标签；没有 `// 01 — STATUS` 类眉标 | 首页/工作台截图与代码走查 |
| 3 | **状态**：禁止静态内容上的呼吸绿点、LIVE/VERIFIED/SYNCED 假状态徽章；状态标只留给报错/逾期等异常 | 状态组件改为 `StatusText`：无底色、无边框、无圆点的等宽文字；仅 `failed` 使用红色，其余状态使用中性文字 | UI 冒烟检查 `completed` 状态的 computed style：`background=rgba(0,0,0,0)`、`border=0px`、`radius=0px` |
| 4 | **泄露**：严禁在界面暴露技术栈或提示词 | 移除标题中的 `⏳` 和空状态里的 `POST /api/v1/runs` 提示；通过 `proOptions={{ hideAttribution: true }}` 隐藏 “React Flow” 归属；BFF 继续把 Key 留在服务端 | UI 冒烟扫描首页与工作台可见文本（`POST /api/v1/runs`、`React Flow`、`Next.js`、`BFF`），并断言没有归属文字节点 |
| 5 | **文案**：删除营销词，只写直白动词 | 副标题只说明“查看 Agent 的每一步执行，从任意一步重做”；按钮为“刷新列表”“运行示例”“从第 6 步重做（分叉）”等动作；覆盖指令占位符说明可选、留空则按原任务继续 | UI 冒烟扫描“赋能、释放潜能、指挥中心”等词；截图走查 |
| 6 | **容器**：禁止卡片套卡片与彩色顶部色条，优先用留白、字号层级和 1px 细分割线分层 | 运行列表改为分割线行；侧栏只用 `border-r` 与横线分区；提示、错误与确认信息去掉圆角色块，改用 2px 左边线与留白；画布节点是唯一“容器”，内部不再嵌套卡片 | 计算样式审计 + 截图走查；工作台侧栏 `box-shadow: none`、`background-image: none` |
| 7 | **图标与场景**：禁止 Emoji 当界面图标，改用统一线宽的单色线性图标；风格服从工具场景 | 标题、按钮、状态均无 Emoji；返回链接使用 1.5 宽单色 SVG 箭头；画布控制条改为中性方角按钮；整体采用调试工具的中性灰白，而非紫蓝渐变或暖纸复古 | UI 冒烟检查首页标题与按钮不含 Emoji；计算样式审计无阴影/渐变/模糊；截图走查 |

## 实现位置

- 设计 token、React Flow 控制条覆盖：`frontend/app/globals.css`
- 页面外壳与列表：`frontend/app/layout.tsx`、`frontend/app/page.tsx`
- 工作台与 fork 面板：`frontend/app/runs/[id]/workspace.tsx`
- 状态文字：`frontend/components/StatusText.tsx`
- 画布布局与节点样式：`frontend/components/TraceGraph.tsx`

## 自动检查范围

`python scripts/ui_smoke.py` 在真实首页与完成态工作台上追加了设计约束抽查（共 39 项检查，含原有功能交互 29 项），结果和截图见 [`UI_EVIDENCE.md`](UI_EVIDENCE.md)。

自动审计覆盖当前首页与一个完成态工作台页面；如果新增失败态、子 Agent 视图或其他页面，仍应按上面七条自查，不能把“当前检查通过”当作对所有状态的视觉回归。像素级视觉回归、多浏览器和移动端布局仍不在自动化范围内。
