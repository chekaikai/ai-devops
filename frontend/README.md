# DevOps 运维平台 · 前端

运维发布平台的前端应用：主机 / K8s / Docker / 服务发布 / 审批 / 监控 / AIOps / 智能助手。

后端见独立仓库 `devops-backend`（Go + MySQL），本仓库构建产物 `dist/` 默认由后端直接托管。

## 技术栈

| 能力 | 选型 |
| --- | --- |
| 框架 | Vue 3.5 + TypeScript（`<script setup>`） |
| 构建 | Vite 5（开发端口 5174） |
| 状态 | Pinia（登录态 / 语言） |
| 服务端状态 | TanStack Query（轮询、缓存、失效） |
| UI | Element Plus + @element-plus/icons-vue |
| 终端 | @xterm/xterm + addon-fit |
| 国际化 | vue-i18n（中文 / English） |

## 快速开始

```bash
npm ci

# 开发（/api 与 WebSocket 代理到 http://127.0.0.1:8081）
npm run dev            # http://127.0.0.1:5174

# 类型检查
npm run typecheck

# 生产构建
npm run build          # 输出 dist/
```

需要先启动后端（`devops-backend`：`go run ./cmd/server`）。
指向其它后端时，改 `vite.config.ts` 里的 proxy target，或设置 `VITE_API_BASE` 作为 API 前缀。

## 目录结构

```text
src/
├── main.ts                 入口（Element Plus、路由、Pinia、Query、图标全量注册）
├── App.vue                 语言 / Element Plus locale 跟随
├── layouts/AppLayout.vue   侧边栏（分组菜单、折叠、主题/语言切换、账户区）
├── pages/
│   ├── DashboardPage.vue          运行总览
│   ├── HostsPage.vue              主机管理
│   ├── MonitorPage.vue            监控大屏
│   ├── MonitorConfigPage.vue      自定义监控
│   ├── K8sPage.vue                K8s 集群（标签页 + 资源浏览）
│   ├── DockerPage.vue             Docker 环境
│   ├── ServicesPage.vue           服务目录（快速发布 / 回滚）
│   ├── ReleasesPage.vue           服务发布列表
│   ├── ReleaseDetailPage.vue      发布详情（SSE 日志、回滚、重试）
│   ├── ApprovalsPage.vue          审批中心
│   ├── ConfigsPage.vue            配置管理
│   ├── IntegrationsPage.vue       Jenkins / GitLab / Gitee
│   ├── RegistriesPage.vue         镜像仓库
│   ├── AiopsPage.vue              AIOps 巡检
│   ├── AssistantPage.vue          智能助手（对话）
│   ├── AgentConfigPage.vue        智能体配置（模型 / MCP）
│   ├── UsersPage.vue              用户与权限
│   ├── AuditPage.vue              操作审计
│   └── SettingsPage.vue           设置（语言、通知渠道）
├── components/
│   ├── PublishDialog.vue          完整发布表单（K8s / 虚拟机）
│   ├── QuickReleaseDialog.vue     服务目录快速发布（分支 + 命名空间）
│   ├── RollbackDialog.vue         服务目录回滚（下拉选版本）
│   ├── ServiceBuildDialog.vue     服务构建配置
│   ├── PipelineStages.vue         流水线阶段视图
│   ├── HostTerminal.vue           主机 SSH 终端
│   ├── PodTerminal.vue            Pod 终端
│   └── DockerTerminal.vue         容器终端
├── lib/
│   ├── api.ts                     fetch 封装：Bearer、401 单飞刷新、错误规范化
│   ├── types.ts                   与后端 JSON 对齐的类型定义
│   └── theme.ts                   深色 / 浅色主题读写
├── stores/                        auth / locale
├── router/                        路由与登录守卫
├── i18n/                          zh.ts / en.ts
└── styles.css                     全局 token、布局骨架、深色主题
```

## 主题

- 默认**深色**，侧边栏底部太阳/月亮按钮切换，选择持久化在 `localStorage`（`layout.theme`）；
- `index.html` 内联脚本在首帧前挂 `html.dark`，避免白屏闪烁；
- 颜色全部走 `styles.css` 里的 CSS 变量（`--bg / --surface / --ink / --line` 等），深色在 `html.dark` 中覆盖，Element Plus 深色变量也已对齐平台配色。

## 国际化

- 文案集中在 `src/i18n/zh.ts` / `en.ts`，页面里统一用 `t('key')`；
- 侧边栏底部可快速切换中英文（同时持久化）；语言也可在「设置 → 界面语言」修改；
- 新增文案时两个语言文件必须同时补齐，缺失会在开发态显示 key。

## 取数与权限

- 所有请求走 `src/lib/api.ts` 的 `request<T>()`：自动带 Bearer、401 时单飞 refresh、错误统一抛 `RequestError`；
- 列表/详情轮询用 TanStack Query（如 K8s 资源 5s、发布列表按需刷新）；
- 发布日志用 SSE（`openStream`），终端用 WebSocket（一次性票据，不能带 Authorization 头）；
- 权限来自 `stores/auth`：`canWrite`（admin/operator）控制写操作，`isAdmin` 控制用户/审计/设置菜单与路由。

## 生产构建注意

本机开发环境对删除文件 / esbuild 写临时文件有限制，因此：

- `npm run build`：本地快速构建，不清理 `dist/`、不压缩；
- `npm run build:release`：完整生产构建（`--mode release`），会清空 `dist/` 并开启压缩；CI 中设置 `CI=true` 时 `npm run build` 也会自动走完整构建。

构建产物 `dist/` 有两种交付方式：
1. 放到后端可执行文件同级的 `dist/`（Go 会自动托管，支持 SPA 回退）；
2. 由 Nginx 托管，`/api` 反代到后端（需要转发 WebSocket 升级，并对 `/api/releases/` 关闭 SSE 缓冲）。

## 常见问题

| 现象 | 处理 |
| --- | --- |
| 打开页面 401 / 反复跳登录 | 后端未启动、`refresh` Cookie 被跨域拦截，或 `CORS_ORIGINS` 未包含前端地址 |
| 终端连不上 | 反向代理缺少 `Upgrade` / `Connection` 头（WebSocket） |
| 发布日志不滚动 | 代理缓冲了 SSE，需要对日志接口关闭 `proxy_buffering` |
| 页面样式全丢 / 布局错乱 | 检查 `src/styles.css` 是否被误覆盖、构建产物是否混用了旧 index.html（强刷一次） |
