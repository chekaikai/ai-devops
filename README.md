# devops运维平台

按「Web UI → 编排层 → Jenkins / GitLab / Prometheus / Kubernetes / AIOps → 主机与集群」落地的运维发布平台。

当前仓库**只保留 Go + Vue 新版**：后端 `backend/`（Go + chi + 纯 Go SQLite），前端 `frontend/`（Vue 3 + Element Plus）。旧的 Node + React 实现已移除。

- 访问地址：<http://localhost:8081>（Go 单进程同时提供 API 与前端静态资源）
- 设计说明：[`docs/go-backend.md`](docs/go-backend.md)；架构演进记录：[`docs/refactor-architecture.md`](docs/refactor-architecture.md)

---

## 一、技术栈

| 层 | 技术 |
| --- | --- |
| 后端 | Go 1.23、`chi` v5、`modernc.org/sqlite`（纯 Go，无 cgo）、`x/crypto/ssh`、`coder/websocket`、`slog` |
| 前端 | Vue 3.5 `<script setup>`、Pinia、Vue Router、Element Plus、TanStack Query、`@xterm/xterm` |
| 数据库 | SQLite（WAL + 外键 + embed SQL 迁移，`schema_migrations` v1~v7） |
| 认证 | JWT access token（15m）+ 可撤销 refresh token（httpOnly Cookie，7d，轮换 + 重放检测） |
| 实时 | SSE（`Last-Event-ID` 断线回放）+ WebSocket（浏览器 SSH 终端） |
| 安全 | SSH / 集成 / K8s / 镜像仓库凭据 AES-256-GCM 加密落库，密文前缀 `enc:v1:` |

架构形态是**模块化单体**，不拆微服务。四层单向依赖：`handler → service → repository → store`，外部能力经 `ports/adapters` 注入。

---

## 二、目录结构

```
.
├── backend/
│   ├── cmd/server/main.go          启动入口
│   └── internal/
│       ├── config/                 环境变量解析，启动期一次性校验
│       ├── store/                  连接、PRAGMA、migrations/0001~0006 SQL
│       ├── jobs/                   任务队列：投递 / 领取 / 取消 / 启动恢复
│       ├── httpx/                  外部系统统一 HTTP 客户端（超时 / TLS / 鉴权 / 单次头部）
│       ├── deploy/                 发布目标抽象：K8s 部署器 / 虚拟机部署器
│       ├── cryptox/                AES-256-GCM 凭据加解密
│       ├── httpapi/  apperr/  identity/  logging/
│       ├── ports/  adapters/      外部能力接口与 mock / real 实现
│       ├── modules/                auth / hosts / metrics / connectivity / releases /
│       │                          approvals / catalog / configs / audit / dashboard /
│       │                          integrations / monitoring / k8s / aiops /
│       │                          registries / users
│       └── app/app.go              组装根（只做 wiring）
├── frontend/
│   ├── src/router/index.ts         路由与菜单
│   ├── src/layouts/AppLayout.vue   侧边栏 + 顶栏
│   ├── src/lib/                    API 客户端、类型定义
│   ├── src/pages/                  15 个页面
│   ├── src/components/             流水线阶段视图、参数化发布弹窗等
│   └── dist/                       生产构建产物（Go 自动挂载）
├── data/platform.db                SQLite 数据库（唯一数据文件）
├── scripts/                        冒烟 / 回归脚本
├── docs/                           设计与架构文档
├── bin/opsdeck3                    当前可执行文件
└── .env                            运行时配置
```

---

## 三、启动

```bash
# 直接运行（推荐）：读取 .env → 自动跑迁移 → 监听 8081
./bin/opsdeck3

# 重新编译后端
cd backend && go build -o ../bin/opsdeck3 ./cmd/server && cd ..

# 前端生产构建（产物 frontend/dist，Go 会自动挂载）
cd frontend && npm install && npm run build && cd ..

# 前端开发模式（Vite 5174，/api 与 WebSocket 代理到 8081）
cd frontend && npm run dev
```

健康检查：`GET /health`、`GET /ready`。

初始账号（数据在 `data/platform.db` 中）。登录框的「账号」可填完整邮箱，也可直接填 `@` 前的账号名，例如 `admin`：

| 角色 | 账号名 | 完整邮箱 | 初始密码 | 权限 |
| --- | --- | --- | --- | --- |
| 平台管理员 | `admin` | `admin@pcxx.local` | `Admin@12345` | 全部，含用户与权限管理 |
| 发布工程师 | `operator` | `operator@pcxx.local` | `Ops@12345` | 提单、下发配置、重试/取消 |
| 审批人 | `approver` | `approver@pcxx.local` | `Approver@12345` | 审批通过 / 驳回 |
| 只读成员 | `viewer` | `viewer@pcxx.local` | `Viewer@12345` | 只读 |

---

## 四、功能地图

| 模块 | 路由 | 能力 |
| --- | --- | --- |
| 主机总览 | `/dashboard` | 主机 CRUD、可编辑 SSH 凭据、连通性探测、浏览器 SSH 终端、真实 /proc 指标 |
| 服务发布 | `/releases` | Jenkins 风格五阶段流水线（横向 stage 视图、SSE 日志回放、审批、重试）。发布按「参数化构建」组织：**K8s 只选版本 + 命名空间 + 服务名称**，**虚拟机只选版本**，其余沿用上一次发布；虚拟机支持三种制品——**镜像 / JAR 包 / WAR 包**（Java 包下发不走镜像，命令用 {{artifact}} 占位）；「Pipeline 脚本」按参数实时渲染出可粘贴、**可编辑**的 Jenkinsfile（agent/options/stages/post 齐全，stage 与平台执行步骤一一对应，编辑后存档、下次沿用）；立即发布只显示版本与目标坐标；默认预演、可切真实执行；可绑定外部 Jenkins + GitLab |
| 镜像仓库 | `/registries` | Docker Registry V2 / Harbor 纳管（凭据加密）、连通性测试、镜像与 tag 浏览、默认来源；发布表单可选仓库与 tag 自动填镜像地址，跳过构建时校验制品是否存在 |
| 集成管理 | `/integrations` | Jenkins / GitLab 地址与凭据加密落库、连通性测试、任务/项目/分支查询、服务级绑定 |
| 监控大屏 | `/monitor` | 平台 KPI、主机水位、自定义面板实时曲线、全屏与 15s 自动刷新 |
| 自定义监控 | `/monitor-config` | 填一个 Prometheus 地址即可试跑 PromQL、编排面板与阈值 |
| K8s 集群 | `/k8s` | 多集群纳管、Token / kubeconfig、节点 / 工作负载 / Pod / 事件、扩缩容与滚动重启 |
| AIOps | `/aiops` | 规则引擎巡检 + 可选 LLM 分析、指纹去重、自动收敛、确认 / 解决流转 |
| 配置管理 / 审批 / 审计 | `/configs` `/approvals` `/audit` | 版本化配置、审批（管理员可自审）、全量操作审计 |
| 用户与权限 | `/users` | 账号增删改、分配角色、重置密码（仅管理员）；顶栏可改自己的密码 |

> AIOps 未配置 `AIOPS_LLM_BASE_URL` / `AIOPS_LLM_API_KEY` 时是**纯规则引擎**，界面会明确标注分析来源，不会把阈值匹配伪装成大模型推断。未接入真实 Prometheus / Jenkins / GitLab / K8s 时，界面也不会用模拟数据冒充真实数据。

---

## 五、配置要点

配置集中在 `.env`，由 `backend/internal/config` 读取并在启动期校验，缺项直接拒绝启动。示例见 `.env.example`。

| 变量 | 说明 |
| --- | --- |
| `API_PORT` | Go 服务端口，默认 `8081` |
| `API_DATABASE_PATH` | 数据库路径，默认 `./data/platform.db` |
| `CREDENTIAL_KEY` | **AES-256-GCM 密钥，32 字节（可 base64）**。⚠️ 更换后已加密的 SSH / Jenkins / GitLab / K8s / 镜像仓库凭据全部无法解密，必须重新录入 |
| `JWT_ACCESS_SECRET` | JWT 签名密钥 |
| `METRICS_BACKEND` | `ssh`（直连读 /proc，默认）/ `mock` / `prometheus` / `auto` |
| `CORS_ORIGINS` | 同源部署无需改动；开发态需包含 Vite 的 `5174` |
| `AIOPS_LLM_*` | 可选，留空即规则引擎 |

各主机 SSH 账号密码、外部系统地址与凭据**优先在界面按对象配置**，加密后落库，密码永不回传浏览器；`.env` 只作全局兜底。

---

## 六、验证与工程约束

```bash
python3 scripts/smoke-auth.py       # 认证 10 项
python3 scripts/smoke-hosts.py      # 主机域 20 项
python3 scripts/smoke-releases.py   # 发布域 + Jenkinsfile 预览/存档 + jar 部署 49 项
python3 scripts/smoke-modules.py    # 新增四模块 45 项
python3 scripts/smoke-users.py      # 用户权限 + 管理员自审批
python3 scripts/smoke-deploy.py     # 双栈发布目标 42 项
python3 scripts/smoke-registry.py   # 镜像仓库 + 立即发布（含换镜像） 76 项
cd backend && go vet ./... && go test ./...
cd frontend && npm run typecheck
```

落地约束：

- 权限变更即时生效：鉴权每次回库读取最新角色，删号或降级后旧令牌立即失效
- 发布任务落 `jobs` 表，进程被强杀后重启能收敛为可重试失败态，不卡单
- 发布目标写在发布单（`target_type` / `target_json` / `dry_run`，迁移 v5）；凭据只按 ID 从加密列读取，不落在发布单里
- 一键重新发布（迁移 v6 的 `skip_build` / `registry_id` / `redeploy_from`）仍生成完整新发布单、自动审批并留审计，不会改写历史记录；**本次镜像在迁移 v7 里独立成列 `releases.image`**，因此换 tag 不必改版本号，历史单的镜像也不会因仓库地址变化而漂移；真实执行前会核对镜像 tag 存在性
- 立即发布改目标时只覆盖传过来的字段（`deploy.Merge`）：K8s 每次重新选命名空间与服务名称，集群与镜像地址仍沿用模板；目标类型一旦从虚拟机切到 K8s，另一类坐标会被整体丢弃，不会把主机 ID 混进 K8s 目标
- 不勾选「真实执行」时全部为预演：只打印将执行的动作，不调用 K8s API、不建立 SSH 连接，日志带 `[预演]` 前缀
- 流水线事件写 `release_events`，SSE 支持 `Last-Event-ID` 精确回放
- 所有 DDL 走版本化迁移；多步写入用事务；列表接口避免 N+1
- 错误统一 `{ "error": { code, message, details, requestId } }`；500 不返回堆栈
- `/health` 与 `/ready` 分离、SIGTERM 优雅停机、SSE 心跳 15s
- 前端生产构建当前关闭压缩与 `emptyOutDir`（本机安全策略限制临时文件写入），CI 上可改回 `minify: true`

---

## 七、已知边界

1. 事件广播为进程内实现，多副本部署需换成 Redis Pub/Sub 或 NATS。
2. 外部系统（Jenkins / GitLab / Prometheus / K8s / 镜像仓库）目前只验证了接口契约与不可达错误路径；真实环境需在界面中填入地址后实测。平台自带的「示例仓库」是明确标注的演示数据，不连接任何外部系统。
3. 灰度权重、指定版本回滚、多级会签尚未实现，状态机已预留扩展位。
