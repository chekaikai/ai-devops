# DevOps 运维平台

一个「能真正用起来」的运维发布平台：主机纳管、K8s / Docker 管理、服务目录、CI/CD 发布流水线、审批、配置下发、监控、AIOps 巡检，以及可以查询平台真实数据的 AI 助手。

- 后端：Go 1.21 单二进制（chi + MySQL 8），前端构建产物由 Go 直接托管，部署只需要「一个进程 + 一个 MySQL」。
- 前端：独立仓库 `devops-frontend`（Vue 3 + TypeScript + Element Plus），默认深色主题。
- 所有外部系统凭据（SSH 密码、K8s kubeconfig、Harbor / GitLab / Gitee Token、模型 API Key）都经 AES-256-GCM 加密后落库，不回传明文。

> 本文档按当前代码的实际状态编写，包含本地开发与生产部署两套流程。

---

## 一、技术栈

| 层 | 选型 | 说明 |
| --- | --- | --- |
| 后端 | Go 1.21 / chi / database/sql | 无 ORM、无 Redis、无消息队列；任务队列在 MySQL 里 |
| 数据库 | MySQL 8.0.19+ | InnoDB / utf8mb4；启动时自动执行迁移 |
| 前端 | Vue 3.5 / TypeScript / Vite 5 | Element Plus + Pinia + TanStack Query |
| 终端 | xterm.js + WebSocket | 主机 / Pod / 容器终端，一次性票据鉴权 |
| 构建 | Kaniko（K8s）/ docker build（虚拟机） | 平台内构建，不强制依赖外部 Jenkins |
| 图表 | Element Plus + 自绘 SVG/CSS | 监控大屏与资源水位 |

---

## 二、目录结构

两个仓库平级放置：

```text
.
├── devops-backend/                 Go 后端（本仓库）
│   ├── cmd/
│   │   ├── server/                 启动入口
│   │   ├── seed-admin/             空库创建第一个管理员
│   │   ├── migrate-sqlite-to-mysql/ 历史 SQLite 数据迁移（一次性）
│   │   └── wsprobe/                WebSocket 连通性探针
│   ├── internal/
│   │   ├── config/                 环境变量解析与启动期校验
│   │   ├── store/                  MySQL 连接池 + 迁移执行器（SQL 见 ../sql/）
│   │   ├── jobs/                   任务队列（投递/领取/取消/启动恢复）
│   │   ├── cryptox/                AES-256-GCM 凭据加解密
│   │   ├── httpx/                  外部系统统一 HTTP 客户端
│   │   ├── deploy/                 部署目标抽象：K8s / 虚拟机
│   │   ├── ports/  adapters/       外部能力接口与 mock / real 实现
│   │   │   └── adapters/build/     Kaniko / docker build 构建引擎
│   │   ├── modules/
│   │   │   ├── auth/ users/        登录、JWT、RBAC、账号管理
│   │   │   ├── hosts/              主机 CRUD、SSH 凭据、终端
│   │   │   ├── metrics/            指标采集（SSH / Prometheus / mock）
│   │   │   ├── connectivity/       SSH 连接与远程执行
│   │   │   ├── catalog/            服务目录、环境目标、git 凭据
│   │   │   ├── releases/           发布单、流水线、审批、回滚、取消
│   │   │   ├── approvals/          审批单只读查询
│   │   │   ├── configs/            配置版本与下发
│   │   │   ├── audit/              操作审计
│   │   │   ├── dashboard/          运行总览聚合
│   │   │   ├── integrations/       Jenkins / GitLab / Gitee
│   │   │   ├── registries/         Harbor / Docker Registry
│   │   │   ├── monitoring/         自定义监控面板与数据源
│   │   │   ├── k8s/                多集群纳管、资源浏览、日志/终端
│   │   │   ├── docker/             Docker 环境（SSH）、容器与镜像
│   │   │   ├── aiops/              规则巡检 + 可选 LLM + 模型 / MCP 配置
│   │   │   ├── assistant/          AI 对话助手（只读平台数据）
│   │   │   ├── artifacts/          jar/war 制品存储
│   │   │   └── settings/           全局设置（通知渠道）
│   │   └── app/app.go              组装根（只做 wiring）
│   ├── scripts/                    冒烟 / 回归脚本
│   ├── docs/                       设计文档、Harbor / Jenkins 部署说明
│   ├── Dockerfile                  前端 + 后端单镜像构建
│   ├── compose.yaml                应用 + MySQL 编排
│   └── .env.example                配置样例
└── devops-frontend/                Vue 前端（独立仓库）
    ├── src/pages/                  页面
    ├── src/components/             终端、发布弹窗、回滚等组件
    ├── src/layouts/AppLayout.vue   侧边栏 + 账户区
    ├── src/lib/                    API 封装与类型
    ├── src/i18n/                   中英文文案
    └── src/styles.css              全局主题（含深色 token）
```

---

## 三、功能地图（当前实际）

侧边栏按「模块分组 + 二级菜单」组织：

### 运行总览
- `/`：主机、发布、审批、K8s 的实时概览；快捷入口。

### 基础设施
| 页面 | 路由 | 能力 |
| --- | --- | --- |
| 主机管理 | `/hosts` | 主机 CRUD、SSH 凭据（编辑时留空即不修改）、连通性探测、真实指标、浏览器 SSH 终端 |
| 平台监控大屏 | `/monitor` | 平台 KPI、主机水位、面板曲线、15s 自动刷新、深色大屏 |
| 业务观测大屏 | `/observability` | 业务观测大屏：业务列表 + 全景业务墙 + 健康度详情；按发布记录推导健康度、SLA、告警、故障时间与资源数 |
| 自定义监控 | `/monitor-config` | 填 Prometheus 地址试跑 PromQL、编排面板与阈值 |

> 「虚拟机环境」模块已下线（迁移 `0005_drop_vm_environments`），虚拟机相关能力通过「主机管理 + 虚拟机发布」使用。

### 容器管理
| 页面 | 路由 | 能力 |
| --- | --- | --- |
| K8s 集群 | `/k8s` | 集群卡片（名称/描述/状态）、容量面板、集群管理 / 工作负载 / 网络 / 存储 / 配置 / 集群资源标签页；资源详情抽屉（概览、图形化编辑、YAML、事件）；扩缩容、滚动重启、Pod 日志与终端 |
| Docker 环境 | `/docker` | 通过 SSH 纳管远端 Docker：环境 CRUD + 连通性测试、环境概要、容器启停/重启/暂停/删除、容器日志与 inspect、镜像列表/删除/清理悬空镜像、容器终端 |

### 服务发布
| 页面 | 路由 | 能力 |
| --- | --- | --- |
| 服务目录 | `/services` | 服务 CRUD、环境目标、构建配置（代码地址/分支/Dockerfile/构建参数/git 凭据）、**快速发布**、**回滚**（下拉选版本，默认上一个版本） |
| 服务发布 | `/releases` | 发布单列表、新建发布（K8s/虚拟机）、立即发布（按历史单复用坐标）、详情、SSE 日志回放、重试、取消、删除、指定版本回滚 |
| 审批中心 | `/approvals` | 多级会签审批、同意/驳回 |
| 配置管理 | `/configs` | 版本化配置、Ansible / SSH / mock 三种下发后端 |
| Jenkins/GitLab | `/integrations` | Jenkins / GitLab / Gitee 集成：地址与凭据加密、连通性测试、项目/分支/提交查询、服务级绑定 |
| 镜像仓库 | `/registries` | Harbor / Docker Registry 纳管、镜像与 tag 浏览、默认仓库、镜像地址推导 |

### 智能运维
| 页面 | 路由 | 能力 |
| --- | --- | --- |
| AIOps 智能运维 | `/aiops` | 规则引擎巡检主机水位/发布失败/K8s 异常；配置模型后可叠加 LLM 分析；问题确认/解决 |
| 智能助手 | `/assistant` | 自然语言查询平台真实数据（主机数量与状态、CPU/内存、发布、待审批、K8s、Docker）；只读工具调用；多模型切换 |
| 智能体配置 | `/aiops/agents` | OpenAI 兼容模型管理（增删改、测试、设为默认）、MCP 工具（SSE / HTTP） |

### 系统管理（仅管理员可见）
| 页面 | 路由 | 能力 |
| --- | --- | --- |
| 用户与权限 | `/users` | 账号 CRUD、角色分配、重置密码 |
| 操作审计 | `/audit` | 全量操作审计查询 |
| 通知设置 | `/notifications` | 独立的通知渠道配置：邮件（QQ/163 SMTP）、企业微信、钉钉、飞书、通用 Webhook，均支持单独测试；界面语言在右上角账户菜单切换 |
| 主题预览 | `/theme-preview` | 7 套正式色板（石墨蓝/深海青/翡翠绿/琥珀橙/玫瑰红/紫罗兰/中性灰）在按钮、表格、侧栏上的浅色/深色预览；正式切换在右上角账户菜单 → 主题皮肤 |

---

## 四、构建与发布链路（当前实现）

### 4.1 CI 选择顺序
1. 服务绑定了外部 Jenkins ⇒ 用该 Jenkins（真实构建）；
2. 未绑定且 `PLATFORM_BUILD=kaniko` ⇒ 平台内构建：
   - K8s 目标：在构建集群跑 Kaniko Job（git clone → build → push）；
   - 虚拟机目标：在后端所在机器执行 `docker build` → `docker push`；
3. 以上都没有 ⇒ 内置适配器（开发/演示环境的 `ADAPTER_MODE=mock`）。

> 未绑定 Jenkins 不会报错；但**显式绑定了一个不可用的 Jenkins 会失败**，这是为了不悄悄回落到模拟。

### 4.2 平台内构建（Kaniko）
- 构建 Job 创建在 `BUILD_NAMESPACE`（默认 `default`），可用 `BUILD_CLUSTER_*` 指定独立构建集群；
- git 凭据来自服务的「构建配置 → git 访问凭据」（私有仓库需填 `用户名:Token`）；
- 推送凭据来自镜像仓库配置，写入临时 Secret 挂到 `/kaniko/.docker`；
- 构建镜像（Kaniko / git）使用 `imagePullPolicy: IfNotPresent`，本地已有镜像时不再回源；
- Docker Hub 拉取受限时，用 `BUILD_REGISTRY_MIRRORS` 指定加速地址（逗号分隔，仅 host，不带 scheme）。

### 4.3 发布状态机
`pending_approval → approved → deploying → success / failed / cancelled / rejected`

- **取消**：`approved / deploying` 取消后立即落 `cancelled`（未完成步骤标记 skipped，前端立刻显示已取消）；执行器随后退出，不会把终态覆盖成 `failed/success`。Kaniko 构建 Pod 实际退出可能还要几十秒。
- **回滚**：服务目录、发布列表、发布详情三个入口都提供「下拉选择版本」，默认上一个成功版本；回滚自动放行并立即执行。
- **重试**：仅 `failed / cancelled` 可重试；重试会复用同一发布单并重置状态。
- **删除**：仅终态发布单可删除，审计与流水线日志一并清理。

### 4.4 服务目录「发布」的语义
- 有 K8s 历史：打开「快速发布」，只选 **分支 / 集群 / 命名空间 / 工作负载 / 容器（可选）**；
- 镜像由平台按分支自动构建，版本号与镜像 tag 自动生成；
- 命名空间里没有同名工作负载时，按默认配置（1 副本 + ClusterIP Service）自动创建；
- 工作负载被缩到 0 副本（服务被关闭）时，发布成功后会**自动拉起为 1 副本**；
- 没有 K8s 历史（或虚拟机服务）：走完整发布表单，确保首次发布能编辑工作负载 YAML。

---

## 五、配置说明

所有运行参数只来自环境变量（`.env` 会自动加载，最多向上找三层）。

### 5.1 基础
| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `APP_ENV` | `development` | `development / test / production` |
| `API_PORT` | `8081` | 监听端口 |
| `LOG_LEVEL` | `info` | `debug / info / warn / error` |
| `CORS_ORIGINS` | `http://localhost:8081,http://localhost:5174` | 允许的来源，逗号分隔 |
| `ARTIFACT_DIR` | `./data/artifacts` | jar/war 制品目录 |

### 5.2 数据库与鉴权
| 变量 | 说明 |
| --- | --- |
| `MYSQL_DSN` | 例：`ops:***@tcp(127.0.0.1:3306)/ops_platform?charset=utf8mb4&parseTime=false` |
| `CREDENTIAL_KEY` | **32 字节**密钥（原文或 base64），用于凭据加密。生成：`openssl rand -base64 32` |
| `JWT_ACCESS_SECRET` | 至少 16 字符，生产必须独立随机 |
| `ACCESS_TOKEN_TTL` | 默认 `15m` |
| `REFRESH_TOKEN_TTL_DAYS` | 默认 `7` |

> ⚠️ `CREDENTIAL_KEY` 一旦启用就**不能更换**：更换后数据库里所有 SSH 密码、kubeconfig、Harbor/GitLab/Gitee Token、模型 Key 都会解不开，只能逐条重新录入。

### 5.3 指标与外部系统
| 变量 | 说明 |
| --- | --- |
| `METRICS_BACKEND` | `auto / mock / prometheus / ssh` |
| `METRICS_SSH_*` | 全局 SSH 采集凭据（主机未单独配置时使用） |
| `PROMETHEUS_URL` / `PROMETHEUS_BEARER_TOKEN` | Prometheus 数据源 |
| `ADAPTER_MODE` | `mock / real`（影响 Jenkins 与构建） |
| `JENKINS_URL` / `JENKINS_USER` / `JENKINS_API_TOKEN` / `JENKINS_VERIFY_SSL` | 外部 Jenkins |
| `ANSIBLE_*` / `CONFIG_DEPLOY_*` | 配置下发后端与参数 |

### 5.4 平台内构建
| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `PLATFORM_BUILD` | `off` | 设为 `kaniko` 开启平台内构建 |
| `KANIKO_IMAGE` | `gcr.io/kaniko-project/executor:latest` | Kaniko 执行器镜像 |
| `BUILD_GIT_IMAGE` | `alpine/git:latest` | clone 用镜像 |
| `BUILD_NAMESPACE` | `default` | 构建 Job 命名空间 |
| `BUILD_TIMEOUT_MS` | `600000` | 构建超时 |
| `BUILD_REGISTRY_MIRRORS` | 空 | Docker Hub 加速地址（逗号分隔，如 `docker.1ms.run,docker.m.daocloud.io`） |
| `BUILD_CLUSTER_KUBECONFIG` / `BUILD_CLUSTER_API_SERVER` / `BUILD_CLUSTER_TOKEN` / `BUILD_CLUSTER_CA_CERT` / `BUILD_CLUSTER_INSECURE` | 空 | 独立构建集群（不配则复用发布目标集群） |

### 5.5 AIOps / 智能助手
| 变量 | 说明 |
| --- | --- |
| `AIOPS_LLM_BASE_URL` / `AIOPS_LLM_API_KEY` / `AIOPS_LLM_MODEL` / `AIOPS_LLM_TIMEOUT_MS` | 可选；不配时 AIOps 为纯规则引擎 |

模型也可以在「智能运维 → 智能体配置」里维护（OpenAI 兼容），支持多个模型；智能助手右上角可切换模型。

---

## 六、本地开发

### 6.1 依赖
- Go 1.21+、Node 20+（或 18+）、MySQL 8.0.19+、Docker（可选，用于镜像构建）

### 6.2 启动 MySQL
```bash
cd devops-backend
docker compose up -d mysql
```

### 6.3 配置
```bash
cp .env.example .env
# 至少填：MYSQL_DSN、CREDENTIAL_KEY、JWT_ACCESS_SECRET
openssl rand -base64 32   # CREDENTIAL_KEY
```

### 6.4 启动后端
```bash
cd devops-backend
go run ./cmd/server          # 监听 :8081，自动执行迁移
```

空库创建管理员：
```bash
go run ./cmd/seed-admin -email admin@pcxx.local -name 管理员 -password 'Admin@12345'
# 或：BOOTSTRAP_ADMIN_PASSWORD='...' go run ./cmd/seed-admin
# 已有账号时自动跳过
```

### 6.5 启动前端
```bash
cd devops-frontend
npm ci
npm run dev                  # http://127.0.0.1:5174，/api 与 WebSocket 代理到 8081
```

### 6.6 常用校验
```bash
go build ./... && go test ./...
cd ../devops-frontend && npm run typecheck && npm run build
```

### 6.7 配套部署文档
- [Harbor 部署与运维](docs/harbor.md)：安装、HTTPS、insecure registry、平台接入、备份升级、排障
- [Jenkins 测试环境与平台对接](docs/jenkins.md)：容器化 Jenkins、任务参数契约、Gitee 凭据、平台绑定与排障
- [Argo CD 部署与使用](docs/argocd.md)：GitOps 部署、仓库接入、Application 示例、与平台/Jenkins 的分工
- [Prometheus / Grafana 本地栈](docs/prometheus-grafana.md)：指标采集与可视化部署、账号、PromQL、Grafana 仪表盘与排障
- [AIOps 巡检报告通知](docs/aiops-report.md)：配置 QQ/163 邮件、飞书机器人，巡检结束后自动推送报告与手动导出 HTML
- [SonarQube 代码质量分析部署方案](docs/sonarqube.md)：Compose 部署、Jenkins 扫描与质量门禁、覆盖率接入、备份升级

---

## 七、部署到生产环境

### 7.1 选择部署形态
| 形态 | 适用场景 | 说明 |
| --- | --- | --- |
| A. 单机二进制 + systemd + Nginx | 中小规模、已有 MySQL | 最省资源；本文推荐 |
| B. Docker Compose | 希望容器化、单机 | 仓库自带 `compose.yaml`（应用 + MySQL） |
| C. Kubernetes | 平台本身要跑在 K8s 上 | 需要外部 MySQL / 制品 PVC |

三种形态运行的是同一个二进制；**前端 `dist/` 必须一起部署**（Go 直接托管），或者由 Nginx 单独托管前端并把 `/api` 反代到后端。

### 7.2 前置准备
1. 一台 Linux 服务器（2C4G 起步）与固定域名；
2. MySQL 8.0.19+ 独立实例（生产不要与应用同机抢内存）；
3. TLS 证书（域名）；
4. 如需镜像构建/部署：Harbor（建议 HTTPS + 可信证书）与目标 K8s 集群的**最小权限** kubeconfig；
5. 如需私有仓库构建：对应 Git 平台（GitLab / Gitee）的只读 Token。

### 7.3 生成生产密钥
```bash
openssl rand -base64 32     # CREDENTIAL_KEY（必须 32 字节）
openssl rand -base64 32     # JWT_ACCESS_SECRET（≥16 字符）
```
> 如果是从已有环境迁移数据，`CREDENTIAL_KEY` 必须沿用旧值，否则历史凭据全部失效。

### 7.4 数据库初始化
```sql
CREATE DATABASE ops_platform CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE USER 'ops'@'%' IDENTIFIED BY '<强密码>';
GRANT ALL PRIVILEGES ON ops_platform.* TO 'ops'@'%';
FLUSH PRIVILEGES;
```
迁移 SQL 不编译进二进制，全部集中在 [sql/](sql/) 目录，应用启动不依赖 SQL 文件。
全新部署执行 [sql/init.sql](sql/init.sql) 一次性初始化（建出完整 schema 并标记全部版本已应用）；
升级执行 [sql/update_sql.sql](sql/update_sql.sql)（基线之后的全部增量变更）。
本地开发如需自动迁移，可自行建「编号_名称.sql」目录并用 `MIGRATIONS_DIR` 指向（默认 `./migrations`）。

### 7.5 构建产物
```bash
# 前端
cd devops-frontend
npm ci
npm run build               # 输出 dist/

# 后端
cd ../devops-backend
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -ldflags="-s -w" -o bin/server ./cmd/server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -ldflags="-s -w" -o bin/seed-admin ./cmd/seed-admin
```

> 当前仓库的 `vite.config.ts` 为了适配本机开发环境关闭了 `minify` 与 `emptyOutDir`。**生产构建请在 CI 中把 `minify` 设为 `true`、`emptyOutDir` 设为 `true`**（或改用 `vite build --minify esbuild`），否则产物体积会大约多出 70%。

目录布局要求：Go 按 `dist`、`../devops-frontend/dist`、`frontend/dist`、`../frontend/dist` 依次查找前端产物；单机部署建议：

```text
/opt/ops-platform/
├── server
├── seed-admin
├── dist/                  # 前端构建产物
├── data/artifacts/        # 制品目录（可挂独立磁盘）
└── .env
```

### 7.6 方式 A：systemd + Nginx（推荐）

`/etc/ops-platform/env`（权限 600）：
```ini
APP_ENV=production
API_PORT=8081
LOG_LEVEL=info
MYSQL_DSN=ops:<强密码>@tcp(127.0.0.1:3306)/ops_platform?charset=utf8mb4&parseTime=false
CREDENTIAL_KEY=<openssl rand -base64 32>
JWT_ACCESS_SECRET=<至少 16 字符>
CORS_ORIGINS=https://ops.example.com
ARTIFACT_DIR=/opt/ops-platform/data/artifacts
ADAPTER_MODE=real
METRICS_BACKEND=auto
METRICS_SSH_USER=root
METRICS_SSH_KEY_PATH=/etc/ops-platform/id_ed25519
PLATFORM_BUILD=kaniko
BUILD_REGISTRY_MIRRORS=docker.1ms.run,docker.m.daocloud.io
# 外部系统按需
JENKINS_URL=
JENKINS_USER=
JENKINS_API_TOKEN=
PROMETHEUS_URL=
AIOPS_LLM_BASE_URL=
AIOPS_LLM_API_KEY=
AIOPS_LLM_MODEL=
```

`/etc/systemd/system/ops-platform.service`：
```ini
[Unit]
Description=DevOps Ops Platform
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=ops
Group=ops
WorkingDirectory=/opt/ops-platform
EnvironmentFile=/etc/ops-platform/env
ExecStart=/opt/ops-platform/server
Restart=always
RestartSec=3
LimitNOFILE=65535
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

```bash
useradd -r -s /sbin/nologin ops
chown -R ops:ops /opt/ops-platform
systemctl daemon-reload
systemctl enable --now ops-platform
systemctl status ops-platform
```

Nginx（80/443，含 WebSocket 升级、SSE 关闭缓冲）：
```nginx
server {
    listen 80;
    server_name ops.example.com;
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl http2;
    server_name ops.example.com;

    ssl_certificate     /etc/nginx/certs/ops.example.com.pem;
    ssl_certificate_key /etc/nginx/certs/ops.example.com.key;

    client_max_body_size 100m;

    location / {
        proxy_pass http://127.0.0.1:8081;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        # 主机 / Pod / 容器终端（WebSocket）
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout 3600s;
    }

    # 发布日志（SSE）：关闭缓冲
    location /api/releases/ {
        proxy_pass http://127.0.0.1:8081;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
    }
}
```

### 7.7 方式 B：Docker Compose
```bash
cd devops-backend
cp .env.docker.example .env.docker
# 填 CREDENTIAL_KEY / JWT_ACCESS_SECRET / MYSQL_* / CORS_ORIGINS 等
docker compose --env-file .env.docker up -d --build
```
- 应用镜像会把前端 `dist/` 一起打进去；
- MySQL 数据在命名卷 `mysql-data`，制品在 `artifacts` 卷；
- 生产建议把 MySQL 换成外部实例（改 `MYSQL_DSN`），并给应用加 TLS 反向代理。

### 7.8 方式 C：Kubernetes 部署
```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: ops-platform
---
apiVersion: v1
kind: Secret
metadata:
  name: ops-platform-env
  namespace: ops-platform
type: Opaque
stringData:
  APP_ENV: production
  API_PORT: "8081"
  MYSQL_DSN: "ops:<密码>@tcp(mysql.example.internal:3306)/ops_platform?charset=utf8mb4&parseTime=false"
  CREDENTIAL_KEY: "<32 字节>"
  JWT_ACCESS_SECRET: "<至少 16 字符>"
  CORS_ORIGINS: "https://ops.example.com"
  ARTIFACT_DIR: "/data/artifacts"
  ADAPTER_MODE: "real"
  PLATFORM_BUILD: "kaniko"
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: ops-platform-artifacts
  namespace: ops-platform
spec:
  accessModes: ["ReadWriteOnce"]
  resources:
    requests:
      storage: 20Gi
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ops-platform
  namespace: ops-platform
spec:
  replicas: 1
  selector:
    matchLabels: { app: ops-platform }
  template:
    metadata:
      labels: { app: ops-platform }
    spec:
      containers:
        - name: app
          image: registry.example.com/ops-platform:<version>
          ports: [{ containerPort: 8081 }]
          envFrom:
            - secretRef: { name: ops-platform-env }
          volumeMounts:
            - { name: artifacts, mountPath: /data/artifacts }
          readinessProbe:
            httpGet: { path: /ready, port: 8081 }
            initialDelaySeconds: 10
            periodSeconds: 10
          livenessProbe:
            httpGet: { path: /health, port: 8081 }
            initialDelaySeconds: 20
            periodSeconds: 20
          resources:
            requests: { cpu: 200m, memory: 256Mi }
            limits: { cpu: "2", memory: 1Gi }
      volumes:
        - name: artifacts
          persistentVolumeClaim: { claimName: ops-platform-artifacts }
---
apiVersion: v1
kind: Service
metadata:
  name: ops-platform
  namespace: ops-platform
spec:
  selector: { app: ops-platform }
  ports: [{ port: 80, targetPort: 8081 }]
```
Ingress 需要额外开启 WebSocket 升级与关闭 SSE 缓冲（Ingress 注解因控制器而异）。

> 注意：应用内任务队列基于 MySQL；多副本部署时每个实例都会参与任务领取，数据库行锁保证同一任务不会被重复执行，但**构建类任务（Kaniko）建议单副本**或使用独立构建集群，避免并发压垮目标集群。

### 7.9 首次初始化
1. 空库创建管理员：
   ```bash
   /opt/ops-platform/seed-admin -email admin@example.com -name 管理员 -password '<强密码>'
   ```
2. 登录后立即修改密码（侧边栏账户菜单）；
3. 设置 → 按需配置 Webhook / SMTP / 企业微信（界面语言在右上角账户菜单切换）；
4. 集成管理 → 添加 Jenkins / GitLab / Gitee，测试连通性；
5. 镜像仓库 → 添加 Harbor（生产用 HTTPS，`insecureTls=false`），设为默认；
6. K8s 集群 → 添加集群（建议最小权限 kubeconfig），测试连接；
7. 主机管理 → 添加主机与 SSH 凭据，确认指标采集正常；
8. 服务目录 → 新建服务、绑定代码仓库与 git 凭据、配置构建分支；
9. 先做一次 **预演（dry-run）** 发布，确认流水线与日志正常，再执行真实发布。

### 7.10 生产验收清单
- [ ] `GET /health`、`GET /ready` 均返回 200；
- [ ] HTTPS 访问正常，`CORS_ORIGINS` 与域名一致；
- [ ] 登录、修改密码、退出正常；
- [ ] 主机 SSH 终端、K8s Pod 终端、Docker 容器终端都能打开（WebSocket 升级正常）；
- [ ] 发布日志能实时滚动（SSE 未被代理缓冲）；
- [ ] 测试一次完整发布：构建 → 推送 Harbor → 部署 → 健康检查；
- [ ] 审计页能看到上述操作记录；
- [ ] 数据库与制品目录已纳入备份；
- [ ] 已清理演示数据（示例仓库、示例服务）。

### 7.11 升级与回滚
```bash
# 1) 备份
mysqldump --single-transaction -u root -p ops_platform > backup-$(date +%F-%H%M).sql
tar czf artifacts-$(date +%F).tar.gz /opt/ops-platform/data/artifacts

# 2) 替换二进制与 dist（保留 .env）
systemctl stop ops-platform
cp bin/server /opt/ops-platform/server
rsync -a --delete devops-frontend/dist/ /opt/ops-platform/dist/
systemctl start ops-platform

# 3) 观察
journalctl -u ops-platform -f
curl -fsS https://ops.example.com/ready
```
- 迁移在启动时自动执行，**升级前必须备份数据库**；
- 回滚 = 换回旧二进制 + 恢复旧数据库备份（新版本可能已执行迁移，不能只回滚二进制）。

### 7.12 备份与密钥
- MySQL：每日 `mysqldump --single-transaction` + 异地保存，保留 ≥7 天；
- 制品目录：`ARTIFACT_DIR` 独立备份；
- 密钥：`CREDENTIAL_KEY`、`JWT_ACCESS_SECRET` 放密码管理器/密钥管理系统，不要进 Git；
- **换 `CREDENTIAL_KEY` 等于所有凭据重新录入**：SSH 密码、kubeconfig、Harbor/GitLab/Gitee Token、模型 Key 全部需要重填；
- 人员离职/泄露时：先改 JWT 密钥（强制重新登录），再轮换各外部系统 Token。

### 7.13 安全加固
- 全站 HTTPS，Harbor 使用可信证书，不要在公网使用 `insecure-registries`；
- 数据库只监听内网/回环，使用独立强密码；
- K8s 使用最小权限 ServiceAccount（平台内构建需要创建 Job/Pod/Secret 的权限）；
- GitLab / Gitee 使用只读 Token（`read_api` / `projects` 只读）；
- 关闭不必要的演示数据，删除示例仓库与服务；
- 管理员账号强密码 + 定期审计登录记录；
- 服务器防火墙只开放 443（和必要的 22）；
- 平台自身不要以 root 运行（systemd 示例已用 `ops` 用户）。

### 7.14 常见问题
| 现象 | 原因 / 处理 |
| --- | --- |
| 凭据报「解密失败：密钥可能已更换」 | `CREDENTIAL_KEY` 变了；用原密钥启动，或重新录入该凭据 |
| 发布成功但 Pod `ImagePullBackOff` | 镜像实际没构建/推送（`PLATFORM_BUILD=off` + mock 构建）；开启 `PLATFORM_BUILD=kaniko` 并确认构建日志有 `Pushed` |
| Kaniko 构建 Pod `ImagePullBackOff` | 构建镜像拉不到（gcr.io / Docker Hub）；预先导入镜像或配置 `BUILD_REGISTRY_MIRRORS` |
| Harbor 访问 404 | 填成了 Gitee/GitHub 等其他平台，或地址不是 Harbor 根地址；Harbor 用 `/api/v2.0`，GitLab 用 `/api/v4`，Gitee 用 `/api/v5` |
| GitLab / Gitee 集成 404 | 地址/类型不匹配（Gitee 不是 GitLab）；集成管理里选择正确的类型 |
| 私有仓库构建报 `could not read Username` | 服务「构建配置」未填 git 凭据；格式为 `用户名:Token` |
| 取消发布后仍显示「发布中」 | 旧版本问题；当前版本取消会立即落 `cancelled`，构建 Pod 退出可能滞后几十秒 |
| K8s 终端 / SSE 无输出 | Nginx 未升级 WebSocket，或未对 `/api/releases/` 关闭缓冲 |

---

## 八、验证与工程约束
- `go build ./...`、`go test ./...` 全绿；
- 迁移文件按版本号嵌入二进制，启动自动执行；
- 外部系统全部经 `ports` 接口抽象，mock / real 由 `ADAPTER_MODE` 切换；
- 凭据统一走 `cryptox`（AES-256-GCM），不写日志、不回传明文；
- 前端 `vue-tsc --noEmit` 与 `vite build` 必须通过。

---

## 九、已知边界
- 「虚拟机环境」模块已移除，相关数据表由迁移 `0005` 删除；
- 设置页只保留真正生效的通知渠道；界面语言在右上角账户菜单切换，其余参数必须改环境变量并重启；
- 智能助手只读：不会替用户执行发布、扩缩容、删除等变更操作；
- AIOps 不接模型时是纯规则引擎，界面会明确标注；
- Gitee 走 OpenAPI v5，只是「代码仓库」集成，不等同于 GitLab；
- Harbor 使用 HTTP + insecure 仅适用于内网测试，生产请配 HTTPS；
- 平台内构建需要目标集群具备创建 Job/Pod/Secret 的 RBAC 与到镜像仓库/代码仓库的网络。
