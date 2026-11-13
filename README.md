# devops 运维平台（后端）

按「Web UI → 编排层 → Jenkins / GitLab / Prometheus / Kubernetes / AIOps → 主机与集群」落地的运维发布平台。

本仓库是**后端**（Go + chi + MySQL 8）。前端（Vue 3 + Element Plus）已拆分为独立仓库 `devops-frontend`，由 Go 单进程通过挂载前端 `dist` 提供静态资源（生产）或由 Vite dev server 独立提供（开发）。生产环境用 Docker Compose 同时启动应用与 MySQL，不需要 Nginx、Redis 或消息队列。

- 访问地址：<http://localhost:8081>（Go 单进程同时提供 API 与前端静态资源）
- 设计说明：[`docs/go-backend.md`](docs/go-backend.md)；架构演进记录：[`docs/refactor-architecture.md`](docs/refactor-architecture.md)

---

## 一、技术栈

| 层 | 技术 |
| --- | --- |
| 后端 | Go 1.23、`chi` v5、`x/crypto/ssh`、`coder/websocket`、`slog` |
| 数据库 | MySQL 8.0.19+（InnoDB / utf8mb4；embed SQL 基线迁移；任务队列用 `FOR UPDATE SKIP LOCKED` 原子领取） |
| 认证 | JWT access token（15m）+ 可撤销 refresh token（httpOnly Cookie，7d，轮换 + 重放检测） |
| 实时 | SSE（`Last-Event-ID` 断线回放）+ WebSocket（浏览器 SSH 终端） |
| 安全 | SSH / 集成 / K8s / 镜像仓库凭据 AES-256-GCM 加密落库，密文前缀 `enc:v1:` |

架构形态是**模块化单体**，不拆微服务。四层单向依赖：`handler → service → repository → store`，外部能力经 `ports/adapters` 注入。

---

## 二、目录结构

```text
.
├── cmd/
│   ├── server/main.go          启动入口
│   ├── migrate-sqlite-to-mysql/ 旧 SQLite 数据一次性搬运工具
│   └── wsprobe/main.go         WebSocket 探针工具
├── internal/
│   ├── config/                 环境变量解析，启动期一次性校验
│   ├── store/                  MySQL 连接池、migrations_mysql/ 基线迁移
│   ├── jobs/                   任务队列：投递 / 领取 / 取消 / 启动恢复
│   ├── httpx/                  外部系统统一 HTTP 客户端（超时 / TLS / 鉴权 / 单次头部）
│   ├── deploy/                 发布目标抽象：K8s 部署器 / 虚拟机部署器（含灰度分批）
│   ├── cryptox/                AES-256-GCM 凭据加解密
│   ├── httpapi/  apperr/  identity/  logging/
│   ├── ports/  adapters/      外部能力接口与 mock / real 实现
│   ├── modules/                auth / hosts / metrics / connectivity / releases /
│   │                          approvals / catalog / configs / audit / dashboard /
│   │                          integrations / monitoring / k8s / aiops /
│   │                          registries / users
│   └── app/app.go              组装根（只做 wiring）
├── scripts/                    冒烟 / 回归脚本
├── docs/                       设计与架构文档
├── Dockerfile                  前端 + 后端单镜像构建
├── compose.yaml                应用 + MySQL 8.0 编排
├── .env.docker.example         容器启动配置模板
├── .env.example                本机开发配置样例（占位值）
└── .gitignore
```

> 本地数据 `data/`、编译产物 `bin/`、真实密钥 `.env*` 均在 `.gitignore` 中，不入库。
> 前端源码在独立仓库 `devops-frontend`，与后端目录同级；Docker 构建会同时打包两者。

---

## 三、启动

### 容器启动（推荐，不需要本机装 MySQL）

```bash
# 1. 准备配置：两个必填密钥可用 openssl 生成
cp .env.docker.example .env.docker
#    CREDENTIAL_KEY=$(openssl rand -base64 32)
#    JWT_ACCESS_SECRET=$(openssl rand -hex 32)

# 2. 构建并启动 app + mysql
docker compose --env-file .env.docker up -d --build

# 3. 查看状态 / 日志
docker compose ps
docker compose logs -f app
```

访问 <http://localhost:8081>。MySQL 只映射到 `127.0.0.1:3306`，供本机客户端排查。
应用启动时会等待 MySQL 就绪并自动执行 `migrations_mysql/0001_init.sql`。

镜像构建上下文是**本仓库的父目录**：`Dockerfile` 同时打包 `devops-backend` 与
`devops-frontend`，Go 进程直接托管前端 `dist/`，因此没有 Nginx。

### 本机开发

```bash
# 1. 准备配置（MYSQL_DSN 指向本机或 compose 里的 MySQL）
cp .env.example .env
docker compose up -d mysql     # 只起数据库；也可以连已有的 MySQL

# 2. 启动后端：读取 .env → 等库就绪 → 跑迁移 → 监听 8081
go run ./cmd/server

# 或编译成二进制再运行
go build -o bin/opsdeck ./cmd/server && ./bin/opsdeck

# 3. 前端（在独立仓库 devops-frontend 中）
#    生产：npm run build → 产物可被 Go 从 dist/ 或 ../devops-frontend/dist 挂载
#    开发：npm run dev   → Vite 5174，/api 与 WebSocket 代理到 8081
```

健康检查：`GET /health`、`GET /ready`（后者会实际查一次 MySQL）。

### 从旧 SQLite 库迁移数据

```bash
# 先启动 MySQL（容器方式）
docker compose up -d mysql

# 目标库为空时执行；主键冲突会自动跳过，可安全重跑
MYSQL_DSN='ops:ops-change-me@tcp(127.0.0.1:3306)/ops_platform?charset=utf8mb4' \
  go run ./cmd/migrate-sqlite-to-mysql -sqlite ./data/platform.db

# 容器内执行（旧库文件先挂载/复制进容器）：
# docker compose exec app /app/migrate-sqlite-to-mysql -sqlite /data/platform.db
```

工具按外键拓扑顺序逐表搬运，保留 `release_events.seq`（SSE 回放时间线）。
旧 SQLite 库默认不强制外键，可能存在指向已删除父记录的子行；工具会在写入前
单独列出这些孤儿行，MySQL 会拒绝它们，因此这部分行会显式标记为「外键孤儿」
跳过，而不是静默丢失。字段截断等真正的写入错误会直接中止并报错。
最后打印源/目标行数核对（目标下限 = 源库行数 − 孤儿行数）。

### 全新空库：创建第一个管理员

空库没有任何账号，登录前先创建管理员。工具只在 `users` 表为空时写入，
已有账号时直接跳过，可安全重复执行：

```bash
docker compose exec -e BOOTSTRAP_ADMIN_PASSWORD='Admin@12345' app \
  /app/seed-admin -email admin@pcxx.local -name 平台管理员
```

### 前端静态资源

后端 `app.go` 里的 `locateWebDist()` 会依次尝试 `dist`、`../devops-frontend/dist`、
`frontend/dist`、`../frontend/dist` 寻找 `index.html`。容器镜像使用 `/app/dist`；
本机开发把前端仓库放在同级目录即可，或直接用 Vite dev server（5174）。

初始账号来自旧库数据迁移。全新空库需要先用管理员账号种子工具创建第一个账号（见下节）。登录框的「账号」可填完整邮箱，也可直接填 `@` 前的账号名，例如 `admin`：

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
| 服务发布 | `/releases` | Jenkins 风格五阶段流水线（横向 stage 视图、SSE 日志回放、审批、重试）。发布按「参数化构建」组织：**K8s 只选版本 + 命名空间 + 服务名称**，**虚拟机只选版本**，其余沿用上一次发布；虚拟机支持三种制品——**镜像 / JAR 包 / WAR 包**（Java 包下发不走镜像，命令用 {{artifact}} 占位）；「Pipeline 脚本」按参数实时渲染出可粘贴、**可编辑**的 Jenkinsfile；立即发布只显示版本与目标坐标；默认预演、可切真实执行；可绑定外部 Jenkins + GitLab。支持 **灰度权重分批放量**、**指定版本回滚**、**多级会签** |
| 镜像仓库 | `/registries` | Docker Registry V2 / Harbor 纳管（凭据加密）、连通性测试、镜像与 tag 浏览、默认来源；发布表单可选仓库与 tag 自动填镜像地址，跳过构建时校验制品是否存在 |
| 集成管理 | `/integrations` | Jenkins / GitLab 地址与凭据加密落库、连通性测试、任务/项目/分支查询、服务级绑定 |
| 监控大屏 | `/monitor` | 平台 KPI、主机水位、自定义面板实时曲线、全屏与 15s 自动刷新 |
| 自定义监控 | `/monitor-config` | 填一个 Prometheus 地址即可试跑 PromQL、编排面板与阈值 |
| K8s 集群 | `/k8s` | 多集群纳管、Token / kubeconfig、节点 / 工作负载 / Pod / 事件、扩缩容与滚动重启 |
| AIOps | `/aiops` | 规则引擎巡检 + 可选 LLM 分析、指纹去重、自动收敛、确认 / 解决流转；可配置自定义模型与 MCP agent |
| 配置管理 / 审批 / 审计 | `/configs` `/approvals` `/audit` | 版本化配置、多级会签审批（管理员可自审）、全量操作审计 |
| 用户与权限 | `/users` | 账号增删改、分配角色、重置密码（仅管理员）；顶栏可改自己的密码 |

### 灰度 / 回滚 / 会签

- **灰度权重**：发布表单可填灰度序列（如 `10,50,100`），虚拟机目标按比例分批重启主机，批间留观察窗口；K8s 由滚动更新天然灰度。
- **指定版本回滚**：成功发布单提供「回滚」入口，回滚是应急操作、自动放行并立即执行，落库留审计、可追溯。
- **多级会签**：发布表单可填会签级名序列（如 `运营审批,安全审批`），审批逐级流转，全部通过才进入发布；单级时行为与旧版一致。

> AIOps 未配置 `AIOPS_LLM_BASE_URL` / `AIOPS_LLM_API_KEY` 时是**纯规则引擎**，界面会明确标注分析来源，不会把阈值匹配伪装成大模型推断。未接入真实 Prometheus / Jenkins / GitLab / K8s 时，界面也不会用模拟数据冒充真实数据。

---

## 五、配置要点

配置集中在 `.env`，由 `internal/config` 读取并在启动期校验，缺项直接拒绝启动。示例见 `.env.example`。

| 变量 | 说明 |
| --- | --- |
| `API_PORT` | Go 服务端口，默认 `8081` |
| `MYSQL_DSN` | **必填**，MySQL 连接串，如 `ops:pass@tcp(mysql:3306)/ops_platform?charset=utf8mb4`；必须包含库名 |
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
go vet ./... && go test ./...
```

落地约束：

- 权限变更即时生效：鉴权每次回库读取最新角色，删号或降级后旧令牌立即失效
- 发布任务落 `jobs` 表，进程被强杀后重启能收敛为可重试失败态，不卡单
- 发布目标写在发布单（`target_type` / `target_json` / `dry_run`）；凭据只按 ID 从加密列读取，不落在发布单里
- 一键重新发布仍生成完整新发布单、自动审批并留审计，不会改写历史记录；本次镜像独立成列 `releases.image`，换 tag 不必改版本号
- 立即发布改目标时只覆盖传过来的字段（`deploy.Merge`）
- 不勾选「真实执行」时全部为预演：只打印将执行的动作，日志带 `[预演]` 前缀
- 流水线事件写 `release_events`，SSE 支持 `Last-Event-ID` 精确回放
- 所有 DDL 走版本化迁移（`migrations_mysql/`）；多步写入用事务；列表接口避免 N+1
- 多副本部署时任务领取用 `SELECT … FOR UPDATE SKIP LOCKED`，同一任务只会被一个副本执行
- 错误统一 `{ "error": { code, message, details, requestId } }`；500 不返回堆栈
- `/health` 与 `/ready` 分离、SIGTERM 优雅停机、SSE 心跳 15s

---

## 七、已知边界

1. 事件广播为进程内实现，多副本部署需换成 Redis Pub/Sub 或 NATS。
2. 外部系统（Jenkins / GitLab / Prometheus / K8s / 镜像仓库）目前只验证了接口契约与不可达错误路径；真实环境需在界面中填入地址后实测。平台自带的「示例仓库」是明确标注的演示数据，不连接任何外部系统。
3. 灰度放量当前仅对**虚拟机目标**按主机分批生效；K8s 依赖 Deployment 滚动更新天然灰度，尚未做基于 Service/Ingress 权重的流量切分。
