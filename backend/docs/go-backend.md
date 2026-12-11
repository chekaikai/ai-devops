# Go + Vue 重写说明

> 状态：**核心功能已全部迁移并通过真实环境验证；旧 Node + React 版已完全移除**。
> 当前仓库只保留 `backend/`（Go）与 `frontend/`（Vue）；数据库已外置为 MySQL 8，
> 生产环境用 `compose.yaml` 同时启动应用与 MySQL，前端 `dist/` 由 Go 进程直接托管。

## 一、这一版到底改了什么

重写不只是换语言，下面四件事在 Node 版结构上做不到，必须换实现方式：

| 问题（Node 版） | 本版做法 | 验证方式 |
| --- | --- | --- |
| 发布执行器把「正在跑」存在内存 Set 里，进程重启后发布单永久卡在 `deploying` | `jobs` 表持久化任务 + 启动时 `Recover()` 收敛为可重试的失败态 | `kill -9` 后重启，3 秒内状态变 `failed`，重试可成功 |
| SSE 进度是纯内存广播，断线重连丢失中间日志 | 事件写 `release_events` 表，支持 `Last-Event-ID` 精确回放 | 用 `last_event_id=0` 重连能补齐历史日志 |
| `ssh_password` 明文落库，读到库文件等于拿到全部机器 root | AES-256-GCM 加密，格式 `enc:v1:<base64>`，启动时自动迁移历史明文 | 冒烟脚本直接查库断言前缀 |
| 密码登录靠 `/usr/bin/expect` 拼内联脚本 | `x/crypto/ssh` 原生密码 / 密钥 / keyboard-interactive | 真实主机探测 + 终端执行命令 |

## 二、技术差异

| 维度 | Node 版 | 本版 |
| --- | --- | --- |
| 语言 / 运行时 | TypeScript + Node 22（部署要带 200MB+ node_modules） | Go 1.23（单文件约 15MB，scp 上去就能跑） |
| HTTP | Express 4 | `chi` v5（贴标准库，中间件模型与 Express 接近） |
| 数据库 | SQLite 单文件（单写者，不能多副本） | MySQL 8（InnoDB / utf8mb4，连接池，可多副本） |
| 迁移 | 代码里的 `migrations[]` 数组 | 集中在 `sql/init.sql`（全新）+ `sql/update_sql.sql`（升级），不编译进二进制、全手动执行；`schema_migrations` 版本表记录；可选 `MIGRATIONS_DIR` 目录做开发期自动迁移 |
| 校验 | zod | handler 内显式规则 + `apperr.Validation` 收集全部问题 |
| 前端 | React 18 + 手写 fetch + 1410 行全局 CSS | Vue 3.5 `<script setup>` + Pinia + TanStack Query + Element Plus |

## 三、目录结构

```
backend/
  cmd/server/main.go            进程入口：配置 → 日志 → 数据库 → 装配 → 监听
  internal/config/              环境变量解析与启动期校验（错一项就拒绝启动）
  internal/store/               MySQL 连接池、等待就绪、embed 迁移
  internal/jobs/                任务队列：投递 / 原子领取 / 取消 / 启动恢复
  internal/httpapi/             中间件、错误渲染、JSON 解析、SSE/WS 能力透传
  internal/identity/            「谁在操作」：User 与 Role（领域层不依赖 HTTP）
  internal/apperr/              业务错误（status + code + message + cause）
  internal/cryptox/             SSH 凭据加解密
  internal/ports/               外部能力接口（Metrics / Jenkins / Automation）
  internal/adapters/            jenkins / ansible / metrics 的 mock 与 real 实现
  internal/modules/
    auth/                       登录、刷新轮换、重放检测、角色中间件、SoD 规则
    hosts/                      CRUD + 视图映射
    hosts/terminal/             一次性票据 + WebSocket + SSH PTY
    connectivity/               SSH 连接与 TCP 探测
    metrics/                    SSH 读 /proc 采集 + 10s 缓存 + 解析测试
    catalog/                    服务目录（服务与其环境目标）
    releases/                   状态机 + 流水线执行器 + 事件存储 + SSE
    approvals/                  审批单仓储与只读查询
    configs/                    配置项 CRUD + 下发执行器
    audit/                      审计写入与查询
    dashboard/                  首页聚合
  internal/app/app.go           组装根：只做 wiring，不写业务判断

frontend/
  src/lib/api.ts                取数层：token、401 单飞刷新、SSE 解析
  src/stores/auth.ts            Pinia 认证状态
  src/layouts/AppLayout.vue     侧边栏 + 顶栏 + 待办角标
  src/pages/                    登录 / 总览 / 主机 / 服务 / 发布 / 发布详情 / 审批 / 配置 / 审计
  src/components/               状态标签、浏览器终端
```

分层契约（单向依赖，禁止反向）：

```
handler → service → repository → store
             ↓
           ports ← adapters（mock / real）
```

`releases` 依赖 `approvals` 的仓储，但审批决策入口放在 `releases.Handler`，
避免 `approvals` 反向 import `releases` 形成循环。

## 四、快速开始

```bash
# 后端：编译 + 启动（监听 8081，直接读现有 platform.db）
cd backend && go build -o ../bin/opsdeck3 ./cmd/server
cd .. && ./bin/opsdeck3

# 前端开发模式（Vite 5174，/api 代理到 8081，ws 也代理）
cd frontend && npm run dev

# 前端生产构建（产物在 frontend/dist，Go 会自动挂载）
cd frontend && npm run build
```

Go 侧会依次寻找 `frontend/dist`、`../frontend/dist`，找到就挂载静态资源并开启 SPA 回退；
找不到只提供 API（此时用 Vite dev server 访问前端）。

启动日志会明确打印每一件事：

```
msg=配置加载完成 database=.../data/platform.db adapterMode=mock metricsBackend=ssh
msg="migration applied" version=3 name=jobs_and_events
msg=外部系统使用模拟适配器 mode=mock
msg=前端静态资源已挂载 dir=.../frontend/dist
msg=指标来源已确定 mode=real source=ssh
msg="HTTP 服务已启动" addr=:8081
```

## 五、接口清单

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/api/auth/login` `/refresh` `/logout` | 登录 / 轮换 / 登出，refresh 走 httpOnly cookie |
| GET | `/api/hosts` | 主机列表 + 汇总 + 指标来源标注 |
| POST/PATCH/DELETE | `/api/hosts` `/{id}` | 主机增改删（含 SSH 凭据，密码只写不回） |
| GET | `/api/hosts/{id}/probe` | TCP + SSH 连通性探测 |
| POST | `/api/hosts/{id}/terminal-ticket` | 换取一次性终端票据（60 秒、单次） |
| WS | `/api/terminal?ticket=` | 交互式终端（每用户并发 3 个） |
| GET/POST | `/api/services` `/{id}` | 服务目录（POST 供发布表单直接输入新服务名时建实体，并预置 prd/dev/qas 环境目标） |
| PUT | `/api/services/{id}/targets` | 维护服务的环境目标（主机组 / 端口 / 副本数） |
| GET/POST | `/api/releases` | 列表 / 创建（同服务同环境只允许一个进行中） |
| GET | `/api/releases/{id}` | 详情（含 5 阶段流水线与目标配置） |
| GET | `/api/releases/{id}/stream` | SSE 进度流，支持 `Last-Event-ID` |
| POST | `/api/releases/{id}/retry` `/cancel` | 重试 / 取消 |
| — | `POST /api/releases` 扩展字段 | `target`（type=k8s/vm、集群或主机 ID、命令）、`dryRun`（缺省 true） |
| GET | `/api/k8s/{id}/options` | 发布表单可选的命名空间与 Deployment |
| GET | `/api/approvals?status=` | 审批列表 + 待办数 |
| POST | `/api/approvals/{id}/approve` `/reject` | 决策（非管理员不能审批自己的单；管理员自审会在审计标注） |
| GET/POST | `/api/configs` | 配置列表 / 新建 |
| GET/PUT | `/api/configs/{id}` | 详情 / 更新（版本 +1） |
| POST | `/api/configs/{id}/deploy` | 下发（202，返回 deploymentId） |
| GET | `/api/configs/deployments/{id}` `/stream` | 下发结果 / 输出流 |
| GET | `/api/dashboard/overview` | 首页聚合 |
| GET | `/api/audit` | 审计查询（仅 admin） |
| GET/POST | `/api/users` | 用户列表 / 新建账号（仅 admin） |
| PATCH/DELETE | `/api/users/{id}` | 改资料与角色 / 删除账号（仅 admin） |
| POST | `/api/users/{id}/password` | 重置指定账号密码（仅 admin） |
| POST | `/api/auth/password` | 修改自己的密码（所有已登录角色） |
| GET | `/health` `/ready` | 存活 / 就绪（分离，避免 DB 挂了仍被判定健康） |

## 六、关键设计说明

**任务队列为什么用表而不是 channel。**
channel 只存在于进程内，进程一挂任务就消失。`jobs` 表用
`UPDATE ... RETURNING` 原子领取，崩溃后重启还能知道「哪些任务本该在跑」。

**取消为什么用轮询而不是广播。**
`cancel_requested` 写库、执行器每秒查一次，代价是最多 1 秒延迟，
换来的是多副本部署时任意实例发出的取消都能生效。

**SSE 为什么不用 `EventSource`。**
它无法设置 `Authorization` 头，令牌只能进 URL，而 URL 会进浏览器历史、
Nginx access log 和 Referer。前端用 `fetch` + `ReadableStream` 自己解析 SSE。

**日志中间件为什么必须实现 `Hijack` / `Flush` / `Unwrap`。**
包装 `ResponseWriter` 成普通结构体会丢掉 `http.Hijacker`，
WebSocket 升级直接返回 501；丢掉 `http.Flusher`，SSE 会「攒着不发」。

## 七、如何验证

```bash
python3 scripts/smoke-auth.py       # 10 项：登录 / 轮换 / 重放 / 权限
python3 scripts/smoke-hosts.py      # 20 项：主机域 + 真实指标 + 凭据不回传
python3 scripts/smoke-releases.py   # 37 项：发布 / 审批 / SSE / 配置下发 / 审计
python3 scripts/smoke-users.py      # 40 项：账号 / 角色 / 改密 / 管理员自审批
python3 scripts/smoke-deploy.py     # 42 项：K8s / 虚拟机双目标、预演与真实执行
go -C backend test ./...            # 指标解析回归测试
go -C backend vet ./...
```

崩溃恢复验证（最能说明这版和上一版的差别）：

```bash
python3 scripts/crash-prepare.py         # 创建并批准一个发布单
pkill -9 -f opsdeck3                     # 流水线跑到一半强杀
./bin/opsdeck3                           # 重启
# 日志出现：已收敛中断的发布单 ... / 已收敛上次进程遗留的执行中任务 count=1
# 查询详情：status=failed，running 步骤变 failed，后续变 skipped，可 retry
```

## 八、已知限制

- **前端产物未压缩**：本机安全策略会拦截 esbuild 写/删临时文件，`vite.config.ts`
  里把 `minify` 与 `emptyOutDir` 关掉了。生产 CI 上改回 `minify: true`、
  `emptyOutDir: true`，产物体积约减少 70%。
- **Element Plus 全量引入**：`element` chunk 约 2.6MB（gzip 565KB）。
  如需瘦身，接 `unplugin-vue-components` 做按需引入。
- **真实适配器未经联调**：`ADAPTER_MODE=real` 的 Jenkins / Ansible 实现已写好
  （触发构建 + 队列解析 + 控制台日志、`ansible-playbook` 调用），
  但当前环境没有可用的 Jenkins 与 playbook 目录，只用 mock 模式验证过。
- **SSE 广播仍是进程内实现**：数据库已经换成 MySQL，多副本可以同时领任务；
  但某个副本上跑的发布只会推给连在该副本的客户端。要多副本完整实时推送，
  需把 `EventStore` 的广播换成 Redis Pub/Sub 或 NATS（落库与回放逻辑不变）。

---

## 九、第二批能力：集成 / 监控 / K8s / AIOps

平台名称已统一为 **DevOps 运维平台**（侧边栏、登录页、页面 title、README）。

### 迁移 v4

`0004_integrations_k8s_monitoring.sql` 新增 5 张表，并给 `services` 追加 4 个绑定列：

| 表 | 用途 |
| --- | --- |
| `integrations` | Jenkins / GitLab 连接信息，`secret` 存密文，唯一约束 `(kind, name)` |
| `k8s_clusters` | 集群 API Server、Token / kubeconfig 密文、CA、默认命名空间 |
| `prom_datasources` | 自定义 Prometheus 地址、认证方式、`is_default` |
| `monitor_panels` | 面板定义（PromQL、单位、图表类型、排序、warn/crit 阈值） |
| `aiops_findings` | 巡检发现项，`fingerprint` 唯一用于幂等去重 |

`services` 新增 `jenkins_integration_id`、`gitlab_integration_id`、`gitlab_project`、`default_branch`。
迁移在真实库上执行过，旧 Node 版读到多出来的列不受影响。

### 新增接口

| 模块 | 端点 |
| --- | --- |
| 集成 | `GET/POST /api/integrations`、`PATCH/DELETE /api/integrations/{id}`、`POST /{id}/test` |
| 集成 | `GET /{id}/jobs`、`/projects`、`/branches`、`/commits` |
| 服务绑定 | `GET/PUT /api/services/{id}/bindings` |
| 监控 | `GET /api/monitoring/screen`、`/datasources`、`/panels`、`/query` |
| 监控 | `POST /api/monitoring/datasources`、`/panels`、`/datasources/{id}/test` |
| K8s | `GET/POST /api/k8s`、`GET /{id}/summary`、`POST /{id}/test`、`/deployments/{name}/scale`、`/restart` |
| AIOps | `GET /api/aiops/findings`、`/stats`、`/rules`、`/last-run`、`POST /run`、`PATCH /findings/{id}/status`、`POST /findings/{id}/analyze` |

### 三个关键取舍

1. **不引入 Jenkins / GitLab / K8s / Prometheus SDK。** 四个系统都只需要 HTTP + JSON 读接口，
   `internal/httpx/client.go` 统一了超时、TLS（自签证书由用户显式勾选）、鉴权方式、
   响应体上限和错误文案。K8s 的 PATCH 额外走 `DoWithContentType`，因为
   `application/json` 会被当成普通 PUT 语义，扩缩容会失败。

2. **外部系统连不上不是 500。** 连通性测试统一返回 `200 + {ok:false, message}`，
   PromQL / 扩缩容这类真实调用失败映射成 `502 upstream`，前端能给出可操作提示，
   不会触发「5xx 自动重试」把错误放大。

3. **AIOps 不假装接了大模型。** 规则引擎的阈值通过 `/api/aiops/rules` 原样返回给界面；
   未配置 LLM 时 `llmEnabled=false`，每条发现的 `analysis` 明确写「规则引擎」。
   配置 OpenAI 兼容接口后才会对高优先级项补一次分析，LLM 失败时保留规则结论。

### 发布流程对接真实 CI/CD

服务绑定 Jenkins 集成后，发布流水线第 2 步通过 `JenkinsResolver` 拿到该集成的
`ports.Jenkins` 客户端（触发构建 → 等队列解析出构建号 → 轮询控制台日志），
**解析失败会让发布直接失败，绝不悄悄回落 mock**。绑定 GitLab 项目后，
创建发布单时记录分支最新真实 commit sha；上游抖动只记 warning 并使用占位值，
不阻塞提单。

### 验证补充

```bash
python3 scripts/smoke-modules.py   # 45 项：集成 / 绑定 / 监控 / K8s / AIOps
```

已验证：密钥不回传、留空密钥编辑不清空、同名 409、类型不匹配 422、viewer 403、
外部系统不可达时错误可解释、大屏单数据源故障不影响整屏、AIOps 二次巡检不重复新增。

### 新增环境变量

```
AIOPS_LLM_BASE_URL=        # 留空 = 纯规则引擎
AIOPS_LLM_API_KEY=         # 配置 BASE_URL 时必填
AIOPS_LLM_MODEL=gpt-4o-mini
AIOPS_LLM_TIMEOUT_MS=20000
```

> `.env` 里 `API_PORT=8081` / `MYSQL_DSN` / `CREDENTIAL_KEY` / `METRICS_BACKEND=auto`
> 是 Go 版专用配置。`CREDENTIAL_KEY` 必须与首次加密历史凭据时一致，
> 换值会导致已加密的 SSH 密码、集成 Token、K8s Token 全部解不开。

---

## 十、第三批能力：用户与权限、账号登录、管理员自审

**用户与权限**（`internal/modules/users/`，三层结构与其它模块一致）：

- 仅 `admin` 可访问 `/api/users/*`，由 `httpapi.RequireRole(identity.RoleAdmin)` 在路由层拦截；
  列表响应只含 `id / email / name / role / roleLabel / createdAt`，密码哈希绝不外泄。
- 支持创建账号、改资料、分配角色、重置密码、删除账号；所有变更写 `audit_logs`
  （`user.create` / `user.update` / `user.password.reset` / `user.delete`）。
- 安全护栏：不能删除当前登录账号、不能取消自己的管理员权限、系统始终保留至少一个管理员；
  邮箱唯一、密码 8~128 字符、角色只接受四种枚举。
- 角色变更、重置密码、删号都会作废旧 refresh token；**鉴权每次回库读取最新角色**，
  因此降级 / 删号后旧 access token 立即失去对应权限，无需等 15 分钟过期。
- 改自己的密码走 `/api/auth/password`（校验原密码，成功后撤销全部会话并由前端引导重新登录），
  不需要管理员权限。

**账号登录**：登录框「账号」既接受完整邮箱，也接受邮箱 `@` 前的账号名（如 `admin`）。
`auth.Repository.FindUserByAccount` 先按邮箱精确查，再按 `lower(substr(email,1,instr(email,'@')-1))`
精确比较账号名且要求唯一命中，避免 `LIKE` 通配符和歧义登录。请求体新增 `account` 字段，
同时兼容旧的 `email` 字段。登录页不再展示演示账号。

**管理员自审**：`auth.AssertNotSelfApproval` 增加角色参数，`admin` 豁免职责分离，
`approver` / `operator` 仍受完整约束。豁免不是静默放行——`releases.Service` 在
`release.approve` / `release.reject` 的审计详情里追加「（管理员自审，已豁免职责分离）」。


---

## 十一、第四批能力：双栈发布目标（K8s / 虚拟机）

发布单不再固定发往 Ansible 主机组。创建时可选 `target.type = k8s | vm`，
两种目标共用同一条 **5 阶段**流水线（阶段数固定，保证 SSE / 进度条 / 重试 / 历史单协议不变），
第 3~5 阶段按目标换名字和动作：

| 阶段 | 共用 | K8s 目标 | 虚拟机目标 |
| --- | --- | --- | --- |
| 1 制品校验 | ✓ | 解析目标镜像与部署坐标 | 同左 |
| 2 Jenkins 构建 | ✓ | 服务绑定的外部 Jenkins 或内置适配器 | 同左 |
| 3 写入目标 | | 更新 K8s 工作负载（`PATCH` 容器镜像；Deployment / StatefulSet 不存在时按表单 YAML 创建） | 下发制品与配置（SSH 执行部署脚本） |
| 4 接管流量 | | 等待滚动就绪（轮询 `observedGeneration` / `updatedReplicas` / `readyReplicas`） | 分批重启服务（SSH 执行重启脚本） |
| 5 验证 | | 服务健康检查（校验运行镜像 + 健康地址） | 服务健康检查（从目标机 `curl` 或 `systemctl is-active`） |

**包结构**：`internal/deploy/` 定义 `Target` / `Request` / `Deployer`，
`K8sDeployer` 通过 `KubeClient` 接口调用 `k8s.Client` 的 `SetImage` / `ApplyManifest` / `RolloutStatus`；
`VMDeployer` 通过 `HostResolver` 拿到 `hosts.Service` 解密后的 SSH 凭据，
用 `connectivity.Exec` 在目标机执行命令。组装根 `app.go` 注入两个 resolver 和
`deploy.Registry`，`releases.Runner` 只认识 `Deployer` 接口，新增第三种目标不必改状态机。

**凭据边界**：`target_json` 只存集群 ID / 主机 ID 与命令模板，不存 token 或密码；
真实连接时才按 ID 从 `k8s_clusters` / `hosts` 的 AES-256-GCM 密文列解密，
明文只在内存中流转，不进 SSE 日志和审计。

**预演与真实执行**：`dry_run` 缺省为 1，接口不传 `dryRun` 时一律预演。
预演只打印「将对哪个目标执行什么」，日志逐行带 `[预演]` 且明确写出
「未调用 K8s API」/「未建立 SSH 连接」；勾选真实执行后才会建立连接，
失败会带出具体集群/主机与原因并让发布单落到 `failed`，绝不静默回落成模拟成功。
界面上预演单的成功态单独显示为「预演通过」，不能冒充绿色的「成功」；成功率统计也只看
`dry_run = 0` 的真实发布单，避免预演记录把指标抬高。预演单没有真实线上版本，不允许作为回滚基线。
`ADAPTER_MODE` 只决定 CI（Jenkins / Ansible 配置下发）适配器，与部署目标是两套独立开关。

**目标选项**：`GET /api/k8s/{id}/options` 读取集群命名空间与工作负载（Deployment + StatefulSet），
供发布表单下拉；虚拟机目标直接复用 `/api/hosts` 的纳管主机列表。
发布表单允许直接输入下拉里没有的工作负载名称：首次发布时表单会生成一份可编辑的
Deployment / StatefulSet YAML，第 3 步按这份 YAML 创建工作负载，并强制把容器镜像替换成本次发布镜像；
副本数、端口、env、resources、探针等其余字段完全按用户编辑的 YAML 生效。
发布单里的 `workloadKind` / `manifest` 只在首次创建时使用，再次发布与回滚会清空 manifest，
只做 `kubectl set image` 语义的镜像更新，避免回放初始 YAML 覆盖线上手改过的配置。

**迁移 v5**：`releases` 增加 `target_type` / `target_json` / `dry_run`，
历史发布单一律按「虚拟机 / 预演」解释，保证老数据可读。

---

## 十二、第五批能力：一键重新发布 + 镜像仓库管理

### 12.1 一键重新发布（Build Now 语义）

需求是「代码仓库已经是最新代码，点一下就发布，不要再新建发布单、填一遍表单、再跑一次 CI」。
实现上没有改写历史发布单（那会破坏审计链），而是**用一个按钮把整条链路做完**：

```
点击「立即发布」
  → 以一条终态发布单（或「服务 + 环境」最近一次成功发布）为模板
  → 克隆 service / env / version / branch / target / 命令模板
  → 生成新发布单 + 审批单 + 5 阶段步骤（同一事务）
  → 审批单直接落 approved（备注写明原因），发布单状态 approved
  → Enqueue(jobs.KindRelease) 立刻执行
  → 第 2 步跳过 Jenkins，只核对镜像 tag，随后进入部署阶段
```

状态机没有新增分支：一键发布走的是 `Service.create(..., autoApprove=true)`，
与手工新建共用同一个事务边界、审计、SSE 与崩溃恢复逻辑。
`redeploy_from` 记录模板 ID，`release.redeploy` 审计里写明「复用哪条单、跳过构建、自动放行审批」，
所以跳过人工步骤不等于不可追踪。模板必须是终态，且同服务同环境不能有进行中单（沿用 `HasActive` 的 409）。

`PipelineFor(targetType, skipBuild)` 保持 **5 阶段**协议不变，仅把第 2 步换成
「复用已有镜像」；`Runner` 在 `skipBuild=true` 时完全不解析服务绑定的 Jenkins，
避免一个配置有误的 CI 让「复用已有制品」的发布莫名失败。

`ImageVerifier` 是函数注入的领域能力，由组装根接 `registries.Service.VerifyImage`：
`releases` 包不认识任何具体仓库。真实执行且绑定真实仓库时，tag 不存在或校验失败会让发布失败
（否则 K8s 会变成 `ImagePullBackOff`）；预演、未绑定仓库、演示仓库只打印明确提示，不阻断流水线。

三个入口：

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| `GET` | `/api/releases/latest?serviceId=&env=` | 取最近可复用配置（成功单优先），供确认框展示 |
| `POST` | `/api/releases/{id}/redeploy` | 以指定历史发布单为模板 |
| `POST` | `/api/releases/redeploy` | 按 `serviceId + env` 自动挑模板（服务目录用） |

请求体所有字段都可省略（`version` / `registryId` / `dryRun` / `skipBuild` 仅覆盖指定项），
`skipBuild` 缺省为 `true`。写操作仍限定 `admin` / `operator`。

### 12.2 镜像仓库模块

`internal/modules/registries/`（复数，与 `deploy.Registry` 部署器注册表区分）：
`repository`（SQL）/ `service`（校验、加密、审计）/ `client`（Registry V2 与 Harbor API）/ `handler`（HTTP）。

- 支持 `docker`（标准 Registry V2）与 `harbor`（优先 `/api/v2.0` 项目 API，失败回落 `/v2/_catalog`）；
- 凭据与 SSH / 集成 / K8s 一样用 AES-256-GCM 加密，接口只回 `hasCredential`，编辑时密码留空即不修改；
- Registry V2 的 Bearer token 按 scope 动态签发，因此给 `httpx.Client` 增加了
  `DoWithHeaders`（单次请求头部），而不是往共享 `Options.Headers` 里并发写；
  `WWW-Authenticate` 挑战应答、token 缓存与 401 重试都封在 `client.go`；
- 域名、项目、镜像名在边界处校验，挡住路径穿越与 query 注入；Harbor 项目最多遍历 20 个。

平台自带一条 `demo=1` 的「示例仓库（演示数据）」：镜像与 tag 逐条带 `demo` 标记，
不发起任何外部请求，界面明确提示。录入第一个真实仓库时默认来源自动交接过去。
连接不可达时 `test` 返回 `ok=false` 且写明原因，读镜像列表返回 502，不伪造成功。

主要接口：`GET /api/registries`、`GET /options`、`POST /`、`PATCH /{id}`、`DELETE /{id}`、
`POST /{id}/test`、`POST /{id}/default`、`GET /{id}/images?keyword=`、`GET /{id}/tags?repo=...`、
`GET /{id}/image-repo?service=...`。发布表单用 `/options` 与 `/image-repo` 自动生成
「仓库域名/项目/服务名」镜像地址，也能直接选 tag 填版本号。

### 12.3 立即发布：镜像独立成列

「立即发布」最初的实现是整条复用模板，镜像跟着版本号走。实际用起来不成立：
代码已合入通常意味着**新打了一个 tag**，要把它推上同一套环境，而不是把旧镜像再发一遍。
于是：

- **迁移 v7**：`releases` 增加 `image`，记录「这次真正部署的镜像地址」。
  空串表示历史数据，读取时回落到 `target.imageRepo + version`，老单仍可读；
- `deploy.SplitImageReference` 拆 repo / tag 时只看最后一个斜杠之后的冒号，
  `registry:5000/app` 的端口不会被误当 tag；`deploy.ValidateImageReference`
  在 handler 层挡掉带协议、带空白、超长的地址；
- `RedeployInput.Image` 可覆盖镜像：`target.imageRepo` 同步成镜像的 repo 部分，
  保证详情页目标摘要与 `image` 一致；不传时按「模板镜像（版本未变）→ target+version 现算」取值；
- 版本号与 tag 解耦：tag 是 `v1.2.3` 时前端自动同步版本号，是 `latest` / `20261107-abc1234`
  时保留原版本号——版本号负责归档与审计，镜像负责实际部署；

### 12.4 参数化发布：只填这次会变的参数

发布入口按 Jenkins「Build with Parameters」组织。一个服务就是一条 pipeline，
点发布时只需要填这次真正会变的参数，其余从该服务上一次发布继承：

- **入口分型**：新建发布拆成「新建 K8s 发布」与「新建虚拟机发布」两个按钮，
  弹窗内不再切换目标类型；环境维目前隐藏（尚未确定用什么区分环境），沿用服务默认环境；
- **K8s**：需要「版本 + 工作负载类型（Deployment / StatefulSet）+ 命名空间 + 服务名称」。
  集群在只有一个时自动选中，多个时在参数区就地切换；版本号既是归档号，
  也默认作为本次镜像的 tag。首次发布（集群里还没有同名工作负载）时，
  参数区下方出现可编辑的 YAML 编辑器，默认按服务名 / 命名空间 / 镜像生成；
- **虚拟机**：只需要「版本」。目标主机、部署命令、重启命令、健康地址全部沿用上一次发布，
  首次发布没有历史时才在参数区下方补一次；
- 镜像（repo + tag + 仓库来源）、跳过构建放在参数区底部，编辑器能改但默认已填好；
- 新建发布一律从**预演**开始，`skipBuild` 重置为 false（完整走一次构建）；
  只有「立即发布」才默认复用镜像并自动放行审批；
- **立即发布是可编辑的「变更」**：版本 / 命名空间 / 服务名称沿用模板，
  镜像（repo + tag）与制品地址仍可修改，不是只读回放；tag 默认沿用模板镜像，
  用户改版本号时 tag 跟随，手动改过镜像后不再自动覆盖。

目标覆盖用 `deploy.Merge(base, override)`：只改传过来的字段。目标类型变化时，
另一类型的坐标整体丢弃——从虚拟机切到 K8s 时不会把 `hostIds` 带过去。
`RedeployInput.Target` 是可选的，handler 校验镜像地址后交给 service 合并再 `Validate`，
所以「只传命名空间 + 服务名称、集群沿用模板」是合法请求。

前端两个组件承载这套交互：

- `components/PublishDialog.vue`：新建发布与立即发布共用，K8s / 虚拟机两套参数区；
  立即发布走精简形态，只留必要参数；
- `components/PipelineStages.vue`：Jenkins Blue Ocean 风格的横向 stage 视图，
  详情页的实跑进度用它渲染。

### 12.5 发布表单里的 Jenkinsfile

「高级参数」最初是一堆输入框，实际用起来的问题是：用户想知道**这次发布到底会执行什么**，
而不是再填一遍已经继承好的字段。于是把这块换成一条真实的声明式流水线：

```groovy
pipeline {
  agent { label 'linux-docker' }
  options {
    timeout(time: 30, unit: 'MINUTES')
    buildDiscarder(logRotator(numToKeepStr: '10'))
    disableConcurrentBuilds()
  }
  environment { SERVICE / ENV / VERSION / IMAGE / NAMESPACE / WORKLOAD / DRY_RUN ... }
  stages { 5 个 stage，与 PipelineFor 一一对应 }
  post { always { cleanWs() } failure { slackSend ... } }
}
```

- `releases.Script(ScriptInput)` 是纯函数：给定服务、环境、目标、版本、镜像，
  返回可直接保存成 Jenkinsfile 的文本，不触网、不落库；
- stage 名称取自 `PipelineFor(targetType, skipBuild)`，**不是另写一份**：
  界面上标注的 5 个阶段、平台 SSE 推的 5 个步骤、贴进 Jenkins 的 5 个 stage 是同一份定义；
- `GET /api/releases/pipeline-script` 是只读接口（无需写权限），
  前端随表单变化实时取；参数 `serviceId/env/targetType/version/image/namespace/deployment/container/skipBuild/dryRun`；
- `groovyString` 只转义 `\` 与 `'`，脚本里的 `$IMAGE` 交给 shell 展开，避免 Groovy、shell 双重插值；
- `DRY_RUN=true` 时脚本里的部署动作变成 `echo`，和平台「默认预演」的语义一致；
- 构建命令按服务 `runtime` 生成（java→maven、node→npm、go→go build、python→pip），
  虚拟机目标用 `ansible-playbook` + `--forks 1` 逐台重启。

**脚本是可编辑的**（不是只读模板）：

- 表单里的脚本区是文本框，默认填入生成脚本，用户可以直接改 stage、命令或增删步骤，
  另有「恢复默认」一键回到平台生成版、「复制」拿走整段；
- **迁移 v8**：`releases` 增加 `pipeline` 列，把用户编辑过的 Jenkinsfile 原样存档。
  空串表示「用平台默认」，非空则这条发布单记录的就是它自己那份脚本，详情页可回看；
- 下次发布沿用上一次的自定义脚本（`RedeployInput.Pipeline` 为 nil 时取模板的 pipeline），
  显式传空串则回到平台默认；
- 骨架（agent / options / post）是所有服务共用的生产惯例，`environment` 与 `stages`
  里的值（服务名、命名空间、workload、镜像、构建命令、主机组）按当前服务、环境、
  目标实时填充——所以「模板通用，参数各自不同」；
- 存档有上限（64KB），超长在 handler 层直接 422，避免把超大文本塞进发布单。

### 12.6 虚拟机非镜像部署：Java 包（jar / war）

虚拟机不总是镜像部署，很多老服务是直接下发 Java 包跑的。服务目录新增**制品类型**：

- **迁移 v9**：`services` 增加 `artifact_type`（image / jar / war，默认 image），
  `catalog` 全程贯通，并提供 `PATCH /api/services/{id}`（`runtime / deployMode / artifactType / healthCheckUrl`）
  供服务目录就地改默认；非法类型（如 exe）422；
- `deploy.Target` 增加 `artifactType` / `artifact` 字段（随 `target_json` 存取，无需新列），
  `Merge` 按字段合并、类型切换时一并丢弃；`Validate` 校验类型取值；
- `Target.Render` 新增 `{{artifact}}` 占位符，部署命令模板因此对 jar/war 与镜像同样友好；
- 发布表单（虚拟机目标）按制品类型切换：image 显示镜像 repo:tag，jar / war 显示
  「制品下载地址或文件名」，部署方式三选一，默认取服务目录的 `artifactType`、其次沿用上次发布；
- Jenkinsfile 同步分叉：jar / war 时 `environment` 写 `ARTIFACT` 而不是 `IMAGE`，
  构建阶段 `curl -T` 上传包而不是 `docker build/push`，下发阶段 `ansible -e artifact=$ARTIFACT`。

### 12.6 迁移与验证

**迁移 v6**：新增 `image_registries` 表；`releases` 增加
`skip_build` / `registry_id` / `redeploy_from`，历史单一律按「走构建 / 未绑定仓库 / 非重新发布」解释。
**迁移 v7**：`releases` 增加 `image`（本次发布镜像快照）。
**迁移 v8**：`releases` 增加 `pipeline`（用户编辑过的 Jenkinsfile 快照，空串=平台默认）。
**迁移 v9**：`services` 增加 `artifact_type`（制品类型 image / jar / war，默认 image）。

`scripts/smoke-releases.py` 增至 49 项，新增 Jenkinsfile 预览 7 条、
「自定义脚本存档回读、超长 422」两条、以及「jar 部署用 ARTIFACT 而非 IMAGE」3 条。

`scripts/smoke-registry.py` 覆盖 76 项：凭据密文落库、默认仓库切换、不可达错误路径、
镜像/tag 浏览、权限隔离；一键发布的自动审批、跳过构建日志、状态冲突、审计留痕、
**自选镜像与版本号解耦、非法镜像地址拒绝**，以及「新建发布绑定镜像仓库」的联动。
既有 6 套回归脚本全部保持通过。

### 12.7 巡检感知「探测失败」主机（修复离线漏检）

AIOps 巡检最初只靠主机的 `status` 字段判离线，但 `status` 是创建时写死、之后不再
更新的静态字段——主机 SSH 实际失联（探测「连接超时」）时，`status` 仍是 `online`，
巡检就漏掉了这台真实故障机。修复链路：

- **迁移 v10**：`hosts` 增加 `last_probe_at` / `last_probe_status` / `last_probe_error`，
  探测结果从此落库；
- `hosts.Probe()` 在每个分支统一回写探测结果（SSH 端口不可达 / 凭据错误 / 命令执行失败
  都记为 `failed`，成功记为 `ok`），`View.LastProbe` 对外暴露最近一次探测；
- `aiops.HostSignal` 增加 `ProbeFailed`，组装层在注入信号时把 `LastProbe.Status=="failed"`
  翻译成 `ProbeFailed=true`；
- 巡检引擎新增分支：`status=online` 但 `ProbeFailed` 的主机，按「主机探测失败」严重告警，
  不再依赖静态 status；
- 发现项列表默认只显示**未解决**（`GET /api/aiops/findings?status=unresolved`），
  已解决的自动隐藏，避免「本轮发现 0 项」与「列表还挂着历史已解决项」的口径矛盾；
  前端默认筛选改为「未解决」，横幅文案改为「本轮命中 N 项」以区别于存量。

**迁移 v10**：`hosts` 增加 `last_probe_at` / `last_probe_status` / `last_probe_error`。
