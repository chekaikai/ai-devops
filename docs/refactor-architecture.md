# 运维发布平台 —— 架构重构方案

> 状态：待评审 · 本文只描述方案，不含代码改动
> 归档说明：本文是重构当时的决策记录，其中引用的 `server/`（Node）与 `web/`（React）源码现已从仓库移除，路径仅作历史对照。
>
> 适用范围（当时）：`server/`（41 个文件 / 5651 行）+ `web/`（18 个文件 / 4794 行）
> 结论先行：**保留模块化单体，不拆微服务、不换框架**。重构目标是修四处被穿透的边界、补齐运行时持久化能力。

---

## 1. 现状评估

### 1.1 技术栈与规模

| 维度 | 现状 |
| --- | --- |
| 形态 | npm workspaces 单仓：`server`（Express + TS）+ `web`（React 18 + Vite） |
| 部署 | 生产单进程，`express.static` 托管 `web/dist` + SPA fallback |
| 存储 | SQLite（better-sqlite3，WAL），版本化迁移 `schema_migrations` v1 / v2 |
| 鉴权 | 内存 access token + 服务端哈希 refresh token（httpOnly cookie） |
| 实时 | SSE（fetch 流式，携带 Authorization）+ WebSocket（xterm + ssh2） |
| 外部集成 | 适配器模式，`mock` / `real` 双实现，`ADAPTER_MODE` 切换 |
| 测试 | **0 个测试文件** |

### 1.2 实际分层（与设计意图的偏差）

代码里有 `routes → service → repository` 三层，`app.ts` 作为组装根显式装配依赖——这个骨架是对的。偏差在于：

- **没有 controller 层**，路由同时承担 zod 校验、业务调度、响应装配；
- **service 会反向依赖传输层和基础设施**；
- **跨模块调用在路由层拼接**（`approvals/routes.ts` 同时持有 `approvalService` 与 `releaseService`），模块间没有明确的公开契约。

### 1.3 问题清单

按「风险」而非「好改程度」排序。

#### P0-1 凭据明文落库

**证据**
- `server/src/infra/db.ts:185` — `ALTER TABLE hosts ADD COLUMN ssh_password TEXT NOT NULL DEFAULT ''`
- `server/src/modules/hosts/service.ts:160` — 直接写入明文
- `server/src/modules/hosts/service.ts:408` — 用「字符串非空」判断 `hasPassword`

**影响**
拿到 `server/data/platform.db` 一个文件，等于拿到全部纳管机器的 SSH 凭据。数据库文件会进备份、会被拷到跳板机、会被 `scp` 走。

**判据**
`strings server/data/platform.db | grep -F '<某台机器的真实密码>'` 必须无输出。

#### P0-2 发布任务状态在内存，进程重启不可恢复

**证据**
- `server/src/modules/releases/runner.ts:23-24` — `active` / `cancelRequested` 均为 `Set<string>` 内存集合
- 全仓无 `recover` / `stuck` 相关逻辑

**影响**
进程在 `deploying` 阶段被杀（发布、OOM、机器重启）后，该发布单永久停在 `deploying`，前端一直转圈，只能人工 `UPDATE releases SET status='failed'`。这是运维平台里最不能接受的失败模式——它会在最需要它准确的时候给你一个错误的「进行中」。

#### P1-1 依赖方向反转

**证据**
- `server/src/modules/releases/service.ts:17` — `import { assertNotSelfApproval } from '../auth/middleware.js'`，`:195` `:236` 调用
- `server/src/modules/releases/service.ts:71` — `private readonly db: Db` 直接注入业务服务

**影响**
「不能自审批」是领域规则（职责分离），却定义在 HTTP 中间件文件里，导致领域层反向依赖传输层。想复用到定时任务、CLI、消息消费者时，会连带引入 express 的 `Request`。`Db` 注入则让 service 与 SQLite 绑定，换库时业务代码要动。

#### P1-2 上帝服务

**证据**
`server/src/modules/hosts/service.ts` — 422 行、9 个公开方法，同时负责：CRUD、审计、SSH 凭据解析（`:363`）、TCP/SSH 探测（`:321`）、指标缓存与聚合（`:373`）、视图映射（`:393`）。

**影响**
两条互不相干的变更轴被焊在同一个文件：
- 改「认证方式」（加密钥加密、加跳板机）→ 动这个文件；
- 改「指标缓存策略」（TTL、预热、降级）→ 也动这个文件。

结果就是任何一处改动都要回归另一处的行为。

#### P2-1 运行时无持久状态，无法多副本

**证据**
- `server/src/infra/eventBus.ts` — 进程内 `EventEmitter`
- `server/src/modules/hosts/terminal.ts` — `TerminalTicketStore` 内存 Map
- `hosts/service.ts:90` — 指标缓存内存

**影响**
起第二个副本后：SSE 只推给「恰好连到同一进程」的客户端，终端 ticket 在另一副本上校验失败（表现为随机 403）。这些不是 bug，是单进程假设的必然结果。

#### P5-1 零测试 + 前后端双份类型

**证据**
- 全仓 0 个 `*.test.ts` / `*.spec.ts`
- `web/src/lib/types.ts` 262 行手工维护，与后端 `HostView`（`hosts/service.ts:34`）/`ReleaseView`（`releases/service.ts:36`）无机械约束

**影响**
上一轮修 CPU 指标解析 bug（`parseCpuLine` 多保留了 `cpu` 字段）是靠手工 curl 发现的。同类回归无法自动拦截。前后端字段改名靠记忆同步。

#### P3-1 前端无数据层

**证据**
- `web/src/pages/Overview.tsx` — 638 行、16 个 `useState`，表格/表单/探测/终端/删除同在一组件
- `web/src/styles.css` — 1410 行全局 CSS
- 各页各自 `useEffect + fetch`；`App.tsx:41` 导航栏 30s 轮询 `/approvals`，审批页又独立请求一次

**影响**
无共享缓存、无请求去重、切页必闪 loading；样式无作用域，改动有全局副作用。

---

## 2. 目标架构

### 2.1 总体形态：模块化单体

**明确不做的事**：不拆微服务。

理由（三条，按权重）：
1. **事务边界保不住**。一次发布的创建要同时写 `releases` + `release_steps`(5 行) + `approvals`，审批决策同时改 `approvals` + `releases`。拆服务即引入分布式事务/Saga，用一个已知正确的东西换一个需要证明正确的东西。
2. **当前痛点不在服务边界**。上面 7 个问题里，6 个是「模块内部结构」与「运行时持久化」，拆服务一个都解决不了。
3. **团队与部署规模不匹配**。单团队、单库、内网单套部署。微服务的收益是独立伸缩与独立发布，这里两者都不需要。

**保留升级路径**：模块间只通过显式 public API 通信、不跨模块访问对方表——这已经让未来按模块拆分成为「移动目录」而不是「重写」。

### 2.2 分层契约（硬规则）

| 层 | 职责 | 允许依赖 | 禁止依赖 |
| --- | --- | --- | --- |
| `routes` | 路由注册、中间件挂载 | controller、http 工具 | service、repository、db、adapters |
| `controller` | zod 校验、DTO 映射、HTTP 状态码 | service（接口）、`@pcxx/contracts` | repository、db、adapters |
| `service` | 业务规则、状态机、事务编排 | repository（接口）、ports（接口） | express、db、config、adapters 具体实现 |
| `repository` | SQL、行↔领域对象映射、事务边界 | db | 其它模块的 repository |

配套的机械化保障（关键：**规则不能靠自觉**）：

- `eslint-plugin-boundaries` 或 `import/no-restricted-paths` 配置上述四层规则，CI 阻断；
- service 层单测中 mock 的是 repository 接口与 ports 接口，不 mock express。

### 2.3 模块地图

```
server/src/
  main.ts                    进程入口（http server + upgrade 分发）
  app.ts                     组装根，只做 wiring，无业务分支
  kernel/                    与业务无关的横切能力
    config/  db/  http/  logger/
    jobs/                    任务表 + worker + 启动恢复
    events/                  事件表 + 回放
    crypto/                  凭据加解密
  ports/                     外部系统接口（仅类型）
    jenkins.port.ts  metrics.port.ts  automation.port.ts  ssh.port.ts
  adapters/                  接口实现
    jenkins/{mock,real}.ts
    prometheus/{mock,real}.ts
    ssh/metrics.ts
    ansible/{mock,real}.ts
  modules/
    auth/          routes controller service repository policy
    hosts/         routes controller service repository
    connectivity/  service credentials            ← 从 hosts 拆出
    metrics/       service cache                  ← 从 hosts 拆出
    services/      routes controller service repository
    releases/      routes controller service state-machine repository
    approvals/     routes controller service repository
    configs/       routes controller service repository
    audit/         routes controller repository
    dashboard/     routes controller service
```

`hosts` 拆分的依据是**变更轴**，不是「代码太长」：

| 模块 | 回答的问题 | 何时会改 |
| --- | --- | --- |
| `hosts` | 这台机器是什么（名字、IP、环境、分组） | 加字段、改归属规则 |
| `connectivity` | 怎么连上去（凭据解析、端口探测、SSH 执行） | 换认证方式、加跳板机、改超时 |
| `metrics` | 连上后看到什么（聚合、缓存、健康度判定） | 换采集后端、调 TTL、改告警阈值 |

拆分后 `HostView` 的装配从 `hosts/service.ts` 的 `toView` 移到 controller 层，作为三个模块输出的组合——**组合是编排，属于应用层，不属于任一领域模块**。

### 2.4 端口与适配器

现状的 `AdapterBundle` 传递的是具体类型（`adapters/types.ts`），目标是让 service 只看到接口：

```ts
// ports/metrics.port.ts
export interface MetricsPort {
  readonly mode: 'mock' | 'real';
  queryHosts(hosts: HostRef[]): Promise<Map<string, HostMetrics>>;
}
```

`SshMetricsClient` 与 `PrometheusClient` 都实现 `MetricsPort`——这正是现状已经做到的（`SshMetricsClient implements PrometheusClient`），只需把接口从「某个实现的类型定义」提升为独立的 `ports/`。

**收益**：`ADAPTER_MODE=mock` 与 `METRICS_BACKEND=ssh` 这两个开关保持不变，但 service 层不再知道「SSH」这个词存在。

### 2.5 运行时模型：任务持久化与事件回放

这是 P0-2 与 P2-1 的统一解。

**任务表**

```sql
CREATE TABLE jobs (
  id           TEXT PRIMARY KEY,
  type         TEXT NOT NULL,              -- 'release.run'
  ref_id       TEXT NOT NULL,              -- releases.id
  status       TEXT NOT NULL,              -- queued | running | succeeded | failed | cancelled
  attempts     INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL DEFAULT 1,
  payload      TEXT NOT NULL DEFAULT '{}',
  last_error   TEXT,
  locked_by    TEXT,                       -- 实例标识
  locked_at    TEXT,
  next_run_at  TEXT NOT NULL,
  created_at   TEXT NOT NULL,
  finished_at  TEXT
);
CREATE INDEX idx_jobs_claim ON jobs(status, next_run_at);
CREATE INDEX idx_jobs_ref ON jobs(type, ref_id);
```

**启动恢复（`kernel/jobs/recover.ts`）**

进程启动时执行，早于 `app.listen`：

1. `running` 且 `locked_at` 早于 5 分钟前的任务 → 置回 `queued`，`attempts += 1`；
2. `attempts >= max_attempts` 的 → 置 `failed`，错误写「进程中断，已超过最大重试次数」；
3. 对应 `releases.status = 'deploying'` 且无活跃任务的 → 置 `failed`，`failure_reason = '执行进程中断'`，当前 `running` 步骤置 `failed`，`pending` 步骤置 `skipped`。

**验收动作**：发布进行到第 3 步时 `kill -9` 服务 → 重启 → 10 秒内该发布单应为 `failed` 且原因明确，而不是永远 `deploying`。

**事件回放**

新增 `release_events` 表（自增 id、release_id、seq、type、payload、created_at），SSE 端点读取 `Last-Event-ID` 请求头：

- 有该头 → 先从表里补发 `id > Last-Event-ID` 的事件，再切到实时推送；
- 无该头 → 只推实时事件。

`eventBus` 保留为「同进程低延迟扇出」的优化，但**不再是正确性来源**。断线重连、跨副本、进程重启三种场景都由表兜底。

**多副本**：`jobs` 表用 `UPDATE ... WHERE status='queued' AND locked_by IS NULL` 的条件更新做抢占，配合 `locked_at` 租约。此时指标缓存与终端 ticket 需要外置（Redis 或库表）——这一步放 P2 末尾，P0/P1 不阻塞。

### 2.6 数据库选型

**P0–P2 保留 SQLite**：单进程、单机部署、数据量小（主机数百、发布单数千），WAL 性能完全够。

**P2 若要多副本**：必须换 PostgreSQL。SQLite 是单写者模型，且把 db 文件放网络存储（NFS/共享盘）做多实例共享是明确的数据损坏路径，不可行。

这也是为什么 P1 必须先把 repository 接口抽干净——接口不变，换库只改 `kernel/db` 与各模块 repository 的实现。

### 2.7 前端架构

| 现状 | 目标 | 解决 |
| --- | --- | --- |
| 各页 `useEffect + fetch` | TanStack Query（统一 queryKey 约定） | 缓存、去重、后台刷新、乐观更新 |
| `Overview.tsx` 638 行 | `features/hosts/` 下 `HostTable` / `HostForm` / `ProbeDialog` / `terminal/` | 单组件职责过多 |
| 手写 `types.ts` | `packages/contracts`（zod schema） | 类型单一来源 |
| `styles.css` 1410 行 | CSS Modules 按 feature 拆分，保留全局 design token | 样式无作用域 |

`HostForm` 建议 `react-hook-form` + `@hookform/resolvers/zod`，与后端共用同一份 schema —— 校验规则只写一次，前后端同时生效。

### 2.8 共享契约包

```
packages/contracts/
  src/host.ts       export const hostInputSchema = z.object({...})
                    export type HostInput = z.infer<typeof hostInputSchema>
  src/release.ts
  src/api.ts        ApiError 结构、分页参数、SSE 事件联合类型
```

- 后端 controller：`hostInputSchema.parse(req.body)` 作为运行时校验（替代当前散落在 routes 里的 zod 定义）；
- 前端：`import type { HostInput } from '@pcxx/contracts'`；
- 两侧版本随 workspace 同步，字段改名立刻在 `tsc` 报错。

---

## 3. 迁移方案

每期都满足：**只做加法迁移、可独立回滚、不阻塞其它期**。

### P0 —— 安全与恢复（改动面：4 个文件 + 1 个迁移）

| 改动 | 文件 |
| --- | --- |
| 凭据加解密模块 | 新增 `kernel/crypto/credential.ts`（AES-256-GCM，key 来自 `CREDENTIAL_KEY`，32 字节 base64） |
| 写入/读取路径切换 | `hosts/service.ts:160` `:238` `:368` `:384` `:408` |
| 历史数据加密化 | 迁移 v3 后启动时扫描：无 `enc:v1:` 前缀的行就地加密（幂等） |
| 启动恢复 | 新增 `kernel/jobs/recover.ts`，在 `main.ts` 中 `app.listen` 之前调用 |

**存储格式**：`enc:v1:<iv_b64>:<tag_b64>:<cipher_b64>`。带前缀是为了让「明文行」和「密文行」可区分，迁移可增量、可回滚（回滚时密文行会被当作密码原文使用而失败，因此回滚需同时回滚数据——这点在发布单里注明）。

**密钥管理**：`CREDENTIAL_KEY` 只从环境变量读，不进库、不进仓、不进 `.env.example` 的真实值。生产环境建议由部署系统注入或接 KMS。**密钥丢失等于所有凭据作废**，需要写入运维手册。

### P1 —— 分层与拆模块（改动面：最大，但纯结构调整）

1. 新建 `ports/`，把 `adapters/types.ts` 里的接口定义迁过去；
2. 每个模块补 `controller.ts`，把 routes 里的 zod 与响应装配移入；
3. `assertNotSelfApproval` 从 `auth/middleware.ts:51` 移到 `auth/policy.ts`（纯函数），middleware 与 service 都 import 它；
4. `ReleaseService` 去掉 `db` 依赖，改为 `releases/repository.ts` 暴露 `transaction<T>(fn)`；
5. `hosts` 拆出 `connectivity`（`resolveSshOptions` / `probe` / `terminalTarget`）与 `metrics`（`loadMetrics` / 缓存 / `toView` 中的健康度判定）；
6. 接 `vitest` + 内存 SQLite 测试夹具，先覆盖 `releases` 状态机与 `metrics` 解析（含已修过的 `parseCpuLine` 回归用例）；
7. 配 `eslint-plugin-boundaries`，规则即 §2.2 的表。

**顺序要求**：先 1→2→3（低风险、纯搬运），再 5（拆模块），最后 6→7（测试与 lint 兜底）。拆模块前没有测试 = 裸奔。

### P2 —— 任务持久化与事件回放（改动面：新增为主）

1. 迁移 v4：`jobs` + `release_events` 两张表；
2. `ReleaseRunner` 的 `start()` 改为「写 job 行」，由 `kernel/jobs/worker.ts` 轮询认领并执行；`cancel()` 改为写 job 的 `cancelled` 标记；
3. SSE 端点支持 `Last-Event-ID` 回放；
4. `recover.ts` 扩展为任务级恢复；
5. （可选，仅多副本需要）指标缓存与终端 ticket 外置；SQLite → PostgreSQL。

**注意**：P2 的 2 是唯一一处「改动会触及核心执行路径」的变更，必须先在 P1 拿到 `releases` 状态机的测试覆盖再动手。

### P3 —— 前端数据层（可与 P1/P2 并行）

1. 建 `packages/contracts`，后端 routes 里的 zod 定义迁入；
2. 接 TanStack Query，逐页替换 `useEffect + fetch`（一页一 PR）；
3. 拆 `Overview.tsx` → `features/hosts/*`；
4. `styles.css` 按 feature 拆 CSS Modules。

---

## 4. 验收标准

结构化改动必须有可执行的判据，否则「重构完成」无法定义。

| # | 判据 | 验证方式 |
| --- | --- | --- |
| 1 | 库中不存在明文 SSH 密码 | `strings server/data/platform.db \| grep -F '<真实密码>'` 无输出 |
| 2 | 进程中断不产生僵尸发布单 | 发布中途 `kill -9` → 重启 → 10s 内状态为 `failed`，原因含「中断」 |
| 3 | 依赖方向不被破坏 | `npm run lint` 在 `service` import express/db 时报错 |
| 4 | 核心路径有测试 | `releases` 状态机全流转、`metrics` 解析、`hosts` CRUD 校验；`npm test` 通过 |
| 5 | 前后端类型一致 | 改 `contracts` 里任一字段名，`npm run typecheck` 两侧同时报错 |
| 6 | 断线可续 | 发布中刷新页面 / 断网 10s，重连后日志无缺失 |
| 7 | 行为零回归 | P0–P3 每期结束后，手动走查：登录 → 加主机 → 探测 → 连终端 → 建发布单 → 审批 → 执行 → 查看记录 |

第 7 条不能省。这是没有端到端测试时的唯一兜底，也是每期 PR 合并前的固定动作。

---

## 5. 风险与边界

**风险**

1. **P1 拆模块期间功能冻结窗口**。`hosts` 被前端多个页面依赖，拆分过程中接口形状会动。缓解：controller 层先落地并保持 HTTP 契约不变，前端零改动。
2. **凭据密钥丢失 = 全部机器失联**。缓解：密钥纳入备份与交接流程；迁移前先导出一次性凭据清单（加密文件），由运维离线保管。
3. **P2 改执行路径引入新的卡单方式**。缓解：jobs worker 必须有「认领超时」与「租约续期」，且 `recover` 逻辑本身要有测试。
4. **重构与需求并行**。缓解：P0 独立、可随时合；P1 按模块小步提交，不做一个大 PR。

**明确不做**

- 不拆微服务（理由见 §2.1）；
- 不换 Web 框架（Express 足够，没有需要 NestJS DI 容器才能解决的复杂度）；
- 不引入 ORM（现有 repository 手写 SQL 清晰可读，Prisma/Drizzle 会带来迁移与类型的双重成本，而当前 SQL 复杂度远未到需要 ORM 的程度）；
- 不做前端微前端 / 不换 UI 库（问题在组件切分与数据层，不在 UI 库）。

---

## 6. 目标目录树（P1/P3 完成后）

```
.
├── packages/
│   └── contracts/             # zod schema + 推导类型，前后端共用
├── server/src/
│   ├── main.ts
│   ├── app.ts                 # 组装根，无业务分支
│   ├── kernel/                # config db http logger jobs events crypto
│   ├── ports/                 # 外部依赖接口
│   ├── adapters/              # 接口实现（mock / real / ssh）
│   └── modules/
│       ├── auth/              # routes controller service repository policy
│       ├── hosts/             # 元数据 CRUD
│       ├── connectivity/      # 凭据解析、连通探测、SSH 执行
│       ├── metrics/           # 聚合、缓存、健康度
│       ├── services/  releases/  approvals/  configs/  audit/  dashboard/
└── web/src/
    ├── app/                   # router、layout
    ├── features/
    │   └── hosts/             # api.ts queries.ts HostTable HostForm ProbeDialog terminal/
    ├── shared/                # ui、format、toast
    └── styles/                # design token + 各 feature 的 module.css
```

---

## 附录：问题与方案对照

| 编号 | 问题 | 解决期次 |
| --- | --- | --- |
| P0-1 | 凭据明文落库 | P0 |
| P0-2 | 发布任务内存态，重启不可恢复 | P0（恢复）+ P2（持久化） |
| P1-1 | 依赖方向反转 | P1 |
| P1-2 | `hosts` 上帝服务 | P1 |
| P2-1 | 无法多副本 | P2 |
| P3-1 | 前端无数据层 | P3 |
| P5-1 | 零测试、双份类型 | P1（测试）+ P3（contracts） |
