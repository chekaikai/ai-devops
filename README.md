# DevOps 运维平台 · 前端

DevOps 运维平台（DevOpsOps）的前端应用，基于 **Vue 3 + TypeScript + Vite + Pinia + TanStack Query + Element Plus**。

## 技术栈

- Vue 3.5 + TypeScript
- Vite 5（开发服务器端口 5174）
- Pinia（状态管理）
- TanStack Query（服务端状态）
- Element Plus（UI 组件库）

## 快速开始

```bash
# 安装依赖
npm install

# 启动开发服务器（默认 5174，/api 代理到后端 8081）
npm run dev

# 类型检查
npm run type-check

# 生产构建（输出到 dist/）
npm run build
```

## 后端对接

开发模式下，`vite.config.ts` 将 `/api` 与 WebSocket 代理到后端 `http://127.0.0.1:8081`。

如需指向其它后端地址，修改 `vite.config.ts` 中 `server.proxy['/api'].target`，或通过 `VITE_API_BASE` 环境变量覆盖 API 前缀。

## 目录结构

```
src/
├── components/     # 通用组件
├── lib/            # 取数层（api.ts）、类型定义（types.ts）
├── pages/          # 页面
├── router/         # 路由
└── stores/         # Pinia store（auth 等）
```

> 后端代码见独立仓库 `aiops-backend`。
