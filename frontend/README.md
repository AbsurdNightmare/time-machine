# Time Machine Frontend

Next.js 16 + React Flow 的工作台。完整说明见根目录 [README.md](../README.md)。

## 本地开发

```bash
npm install
npm run dev
```

打开 <http://localhost:3100>。默认端口是 3100（避免 Windows 上 3000 被 Hyper-V/WSL 的排除端口段占用）；需要 3000 时用 `npm run dev:3000`。

默认读取 `.env.local`；没有就复制 `.env.example`：

```bash
cp .env.example .env.local
```

## 页面

- `/`：运行列表，可创建内置示例运行。
- `/runs/[id]`：实时画布、时间轴、节点详情、fork。
- `/api/runs/[id]/fork`：BFF，服务端注入 `TM_API_KEY`，避免 Key 进入浏览器 bundle。

## 构建

```bash
npm run build
npm run lint
```
