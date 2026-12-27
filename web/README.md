# Personal Agent Web

Personal Agent 的 React 客户端。聊天页支持 GitHub 登录、SSE 流式回复、历史会话、Markdown 代码高亮和图片预览。外部图片需要用户确认后才会加载。

Trace 页面可在架构图与执行时间线之间切换，查看请求经过的节点、耗时、模型回退、输入输出 Token 和已知费用。缺失数据与估算值会单独标注。访问权限和会话隔离由服务端校验。

## 本地开发

使用 Node.js 24 和 npm。从仓库根目录进入 `web/` 后执行下方命令。[CI 与发布](../docs/ci.md) 使用本目录的源码、锁文件和 Worker。

```sh
npm ci --ignore-scripts
npm run dev
```

前端通过同源的 `/auth/` 和 `/v1/` 接口访问后端。单独运行开发服务器不包含登录服务或模型。浏览器测试会模拟会话、流式消息和链路数据，无需真实账号。

## 检查

```sh
npm test
npx playwright install chromium
npm run test:e2e
```

`npm run build` 生成静态文件。端到端测试会先构建，再用 Playwright 测试构建产物。已安装 Chrome 时，也可以直接运行 `PLAYWRIGHT_CHANNEL=chrome npm run test:e2e`。
