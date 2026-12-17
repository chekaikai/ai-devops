# ai-devops 部署说明（前后端分开部署）

## 拓扑

```
                    172.16.111.41 构建机（有外网）
                    ├─ go 编译 server / seed-admin / migrate-sqlite-to-mysql
                    ├─ npm ci + vite build 产出 dist
                    └─ docker build → docker push
                              │
                              ▼
   172.16.111.45  nexus  ctmc-nexus-01:5000/ops-platform/ai-devops-{backend,frontend}:v1
                              │  kubelet 拉取（insecure-registries 已配置）
                              ▼
   172.16.111.46/47/48  k8s 集群 namespace ai-devops
   ├─ Deployment ai-devops-backend  (Go API, 8081, ClusterIP)
   ├─ Deployment ai-devops-frontend (nginx + dist, 2 副本, NodePort 30080)
   └─ PVC ops-platform-artifacts (nfs-storage, 10Gi)

   172.16.111.49:3306  MySQL 8.4  库 test / 账号 test
```

访问入口：**http://172.16.111.46:30080/**（47、48 同样可用）

- 浏览器只访问前端；`/api/*` 由前端容器里的 nginx 反代到 `ai-devops-backend.ai-devops.svc.cluster.local:8081`
- 因此 `/api` 与页面同源，不需要 CORS；WebSocket（终端、日志流）由 nginx 带 `Upgrade` 头转发，超时放宽到 3600s

## 目录

| 文件 | 作用 |
| --- | --- |
| `Dockerfile.backend` / `Dockerfile.frontend` | 标准多阶段构建（构建机可直连镜像站时用） |
| `Dockerfile.backend.prebuilt` / `Dockerfile.frontend.prebuilt` | 本机先编译产物、镜像只做组装（内网拉不到 golang/node 大镜像时用，本次即走这条） |
| `nginx.conf` | 前端 nginx：静态资源 + `/api` 反代 + SPA 回退 |
| `00-namespace.yaml` `10-pvc.yaml` `30-backend.yaml` `31-frontend.yaml` | k8s 清单 |
| `20-secret-env.example.yaml` | 运行时环境变量模板（真实值不进仓库） |
| `40-seed-admin-job.yaml` | 空库时创建首个管理员（已有账号会跳过） |
| `build-native-41.sh` | 41 上 go/npm 原生编译，产出 `out/bin` 与 `out/dist` |
| `assemble-images.sh` | 41 上组装镜像并推送到 nexus |
| `setup-build-host-41.sh` | 41 上启动 docker，配置加速与 nexus 免 TLS |
| `db-init.sh` | 初始化空库，检查已有库的迁移版本 |

## 构建（172.16.111.41）

41 直连 Docker Hub 不通，只有 daocloud 镜像站与 npm/goproxy 可达，因此：

```bash
# 一次性：启动 docker + 配置镜像加速与 insecure-registries
sudo bash setup-build-host-41.sh

# 1. 源码放到 /home/test/ai-devops
# 2. 原生编译（go 1.24.2 / node 20 已在机器上）
bash /home/test/build-native-41.sh      # → /home/test/out/{bin,dist,ctx}

# 3. 组装镜像并推送
sudo bash /home/test/assemble-images.sh
```

若某天构建机能直连镜像站，可用标准 Dockerfile 一把构建（上下文是仓库根）：

```bash
docker build -f deploy/k8s/Dockerfile.backend  -t ctmc-nexus-01:5000/ops-platform/ai-devops-backend:v1 .
docker build -f deploy/k8s/Dockerfile.frontend -t ctmc-nexus-01:5000/ops-platform/ai-devops-frontend:v1 .
```

## 首次部署

```bash
# 1. 创建命名空间及镜像仓库拉取凭据
kubectl apply -f 00-namespace.yaml
kubectl -n ai-devops create secret docker-registry nexus-cred \
  --docker-server=ctmc-nexus-01:5000 --docker-username=admin --docker-password=<nexus密码>

# 2. 运行时配置（值见 20-secret-env.example.yaml）
kubectl -n ai-devops create secret generic ops-platform-env \
  --from-env-file=ops-platform.env --dry-run=client -o yaml | kubectl apply -f -

# 3. 从密钥管理系统注入 DBHOST、DBUSER、DBPASS、DBNAME，可选 DBPORT（默认 3306）
bash db-init.sh

# 4. 应用负载
kubectl apply -f 00-namespace.yaml -f 10-pvc.yaml -f 30-backend.yaml -f 31-frontend.yaml

# 5. 从只含密码的本地文件创建首次引导 Secret，文件路径由部署者提供
kubectl -n ai-devops create secret generic ops-bootstrap-admin --from-file=password="$BOOTSTRAP_PASSWORD_FILE"
# Job 完成后可删除此专用 Secret。
kubectl apply -f 40-seed-admin-job.yaml
```

## v16 升级到 v17

1. 停止提交新发布和配置下发，排空队列及正在执行的外部构建、部署。记录后端原副本数，停掉所有旧版本 Worker，再应用 SQL。旧 Worker 的启动恢复逻辑会修改新版本的任务。
2. 检查下列查询。若同一环境已有多个活动发布，请先核对实际发布并处理冲突。备份数据库；MySQL DDL 会隐式提交。
3. 在目标库执行 `sql/upgrade-16-to-17.sql`，确认版本为 17，再启动新版后端并恢复原副本数。回退旧二进制之前同样排空并停掉新版 Worker。

```sql
SELECT MAX(version) FROM schema_migrations;
SELECT service_id, env, COUNT(*) AS active_count FROM releases
WHERE status IN ('pending_approval','approved','deploying','rolling_back')
GROUP BY service_id, env HAVING COUNT(*) > 1;
SELECT kind, status, COUNT(*) FROM jobs WHERE status IN ('queued','running') GROUP BY kind, status;
```

Worker 的租约为 30 秒。已领取、尚未进入业务处理器的任务可以重新排队；执行中的任务丢失租约后，先核对构建系统、集群或主机的实际结果，再决定是否重试。历史发布单缺少镜像摘要时沿用原镜像引用。使用 `build-images.sh` 时通过环境注入 `REGISTRY_USER`、`REGISTRY_PASSWORD`。已使用旧版脚本中的固定密码时，需要在对应系统轮换。

## v17 升级到 v18

v18 增加 `outbox_events`（Transactional Outbox）与 `jobs.max_attempts`（任务最大尝试次数）。

1. 与 v17 一样先排空队列、停掉旧 Worker 并备份数据库。
2. 确认版本与结构一致：

   ```sql
   SELECT MAX(version) FROM schema_migrations;                 -- 期望 17
   SELECT COUNT(*) FROM information_schema.tables
    WHERE table_schema=DATABASE() AND table_name='outbox_events';  -- 期望 0
   ```

3. 结构比记录更靠前（例如记录停在 13、但 `releases.language` 已存在）时，先执行
   `backend/sql/repair_schema.sql` 做幂等对齐，它会逐列查 `information_schema` 后
   才 ALTER，并在加唯一键前检查重复活动发布单。
4. 正常 v17 库直接执行 `sql/upgrade-17-to-18.sql`，确认版本为 18 后启动新版后端。
5. v18 起发布状态事件改由发件箱投递：审批/重试/回滚成功后事件可能延迟一个轮询周期
   （500ms）出现在 SSE，属于正常现象；`outbox_events` 中 `status='dead'` 的记录需要
   人工排查后补投。

## v18 升级到 v19

v19 是第二阶段的 DAG Pipeline Engine，只新增表，不修改任何既有表：

- `pipelines` / `pipeline_versions` / `pipeline_stages` / `pipeline_steps`：定义与版本快照；
- `pipeline_executions` / `stage_executions` / `step_executions`：三层执行记录；
- `pipeline_artifacts` / `pipeline_approvals` / `pipeline_variables` / `pipeline_events`：
  制品、审批、变量与事件回放。

升级步骤：

1. 备份数据库。本版本是纯增量 DDL，**不需要排空发布队列**：旧版后端不认识新表，
   升级 SQL 先执行、后端后滚动即可；回退时旧二进制会忽略这些表。
2. 确认当前版本为 18：

   ```sql
   SELECT MAX(version) FROM schema_migrations;   -- 期望 18
   ```

3. 执行 `sql/upgrade-18-to-19.sql`，确认版本为 19 且 11 张表就位：

   ```sql
   SELECT MAX(version) FROM schema_migrations;   -- 期望 19
   SELECT COUNT(*) FROM information_schema.tables
    WHERE table_schema=DATABASE()
      AND table_name IN ('pipelines','pipeline_versions','pipeline_stages','pipeline_steps',
                         'pipeline_executions','stage_executions','step_executions',
                         'pipeline_artifacts','pipeline_approvals','pipeline_variables','pipeline_events');
   -- 期望 11
   ```

4. 结构比记录更靠前时，先执行 `backend/sql/repair_schema.sql`（幂等，含单元自检），
   再执行增量脚本。
5. 滚动新版后端。`pipeline` 任务与 `release` / `config_deploy` 共用同一张 `jobs` 表，
   多副本部署时不需要额外的选举：任务租约机制保证同一执行只有一个 Worker。
6. 第二阶段只注册内置插件 `echo` / `wait` / `noop`；GitLab、SonarQube、Kaniko 等
   真实插件属于第三阶段，未注册的插件会在保存流水线时直接返回 422。

## Schema 升级（手工，无自动迁移）

镜像里**刻意不带** `migrations` 目录：后端启动会打一条
`迁移目录不存在，跳过自动迁移` 然后继续提供服务。schema 只由人执行 SQL 变更。

升级流程：

1. **先比对版本**，不要凭日志猜：

   ```sql
   SELECT MAX(version) FROM schema_migrations;
   ```

2. 代码用到但库没有的列/表，就是区间内的增量。本次实例（库停在 13）：

   ```sql
   -- 报错 Unknown column 'image_host' / 'r.language'
   -- 说明缺 0014 / 0015 / 0016，执行存档补丁：
   mysql --ssl-mode=DISABLED -h 172.16.111.49 -u test -p test \
     < sql/upgrade-13-to-16.sql
   ```

3. 每条增量也都能在 `backend/sql/update_sql.sql` 里按 `===== 00xx_xxx.sql =====`
   注释找到原文，按需裁剪成只执行缺的那几段。

4. 建议先 `mysqldump` 备份（命令见补丁文件头注释）。

5. 全新库直接执行 `sql/init.sql`：它含截至 v16 的全部结构与版本记录，**不要**再跑
   `update_sql.sql`。

注意：`ALTER ... ADD COLUMN` / `DROP COLUMN` 非幂等，同一补丁跑第二遍会报
`Duplicate column` / `Can't DROP`。执行前一定先确认 `MAX(version)`。

## 配置要点

- `CONFIG_DEPLOY_BACKEND` 只能是 `ansible` / `ssh`；`METRICS_BACKEND` 只能是 `auto` / `ssh`；`PLATFORM_BUILD` 只能是 `off` / `kaniko`。写错会在启动期直接拒绝启动（不是运行期才报错）。
- `CREDENTIAL_KEY` 必须恰好 32 字节；一旦启用，库里已加密的 SSH / Jenkins / K8s 凭据就与它绑定，换 key 等于全部作废。
- 后端镜像不装前端 `dist`，启动日志出现「未找到 frontend/dist，仅提供 API」是预期的。
- **`COOKIE_SECURE` 与访问协议必须匹配**：本环境是 `http://172.16.111.46:30080`，必须配 `false`。默认 `auto` 会按 `APP_ENV=production` 推断成 `true`，浏览器会拒收带 `Secure` 的 refresh cookie，表现为「一刷新就回登录页」。
- **主机规格由探测采集**：点「探测」时后端通过 SSH 读远端 `/etc/os-release`、`nproc`、`/proc/meminfo`，把真实 OS / CPU / 内存回写 `hosts` 表；添加主机时不必手填，留空即可。内存按 `MemTotal` 展示（8G 机器通常显示 7.2~7.5G，属正常）。
- 制品（jar/war）落盘在 PVC `ops-platform-artifacts`，Pod 重建不丢。
- 后端 `replicas` 保持 1：PVC 是 RWO，且平台内构建会写 `/data/artifacts`。

## 平台内构建（kaniko）：依赖与基础镜像

集群节点无外网，构建 Pod 能完成一次完整构建靠三件事，缺一个就卡在对应阶段：

| 阶段 | 失败表现 | 依赖的配置 |
| --- | --- | --- |
| git clone | `dial tcp ... i/o timeout` | `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`，后端自动注入构建容器 |
| mvn 下载依赖 | `Connect to maven.aliyun.com:443 failed: Connect timed out` | **首选**：`BUILD_MAVEN_MIRROR` 指向 nexus 的 maven 仓库，依赖全走内网（见下节）。兜底：Maven 只认 `settings.xml` 的 `<proxies>`，平台生成 `/workspace/.mvn-proxy-settings.xml`（http、https **各一条**）并用 `MAVEN_ARGS=-s` 注入 |
| 拉基础镜像（FROM） | `Retrieving image manifest ...` 后超时 / `server gave HTTP response to HTTPS client` | `BUILD_BASE_IMAGES` 注入 `--build-arg=BASE_IMAGE=...`；Dockerfile 需 `ARG BASE_IMAGE` + `FROM ${BASE_IMAGE}`；纯 HTTP 的 nexus 还要 `--insecure-pull`（平台按仓库的 `insecureTls` 自动加） |
| 推送镜像 | `server gave HTTP response to HTTPS client` | 镜像仓库记录的 `insecureTls=true`（UI 或 `PATCH /api/registries/{id}`），平台加 `--insecure` |
| 部署拉镜像 | `ImagePullBackOff` | 节点 `insecure-registries` 含 `ctmc-nexus-01:5000`，且镜像地址用域名 |

注意事项：
- 编译镜像按语言配置（`BUILD_JAVA_IMAGE` 等），留空表示该语言不编译、直接按 Dockerfile 构建（多阶段 Dockerfile 适用）。
- 构建 Job 名带随机后缀（`build-<镜像>-<6位>`），失败残留不会阻塞下一次发布；成功/失败后 Job 都会被删除，日志已按发布单归档。
- 想知道 kaniko 实际参数：`kubectl get job -n default -o json`，看容器 `args`。

### Maven 依赖缓存（走内网 nexus，实测编译 3m43s → 6s）

每次构建都是全新 Pod，`/workspace/.m2` 为空。若不处理，mvn 每次都经 squid 去公网
重下全套插件与依赖——实测 3 分 43 秒，占整条流水线 87%。

做法是把依赖一次性灌进 nexus 的 maven hosted 仓库，编译时只访问内网：

1. `BUILD_MAVEN_MIRROR=http://<nexus>/repository/maven-releases/`
   平台据此在 compile 前生成带 `<mirrors>` 的 settings.xml，把 central 全部转给该仓库，
   同时把该主机名加进 `nonProxyHosts`（内网请求不能经 squid）。
   - 用 `maven-releases`（hosted）而不是 `maven-public`（group）：group 里含 `maven-central`
     proxy，未命中的请求会去公网等超时，反而更慢。
2. 依赖怎么进 nexus：在能出网的机器上预热一份 `.m2`，再用 `upload-m2-to-nexus.py` 批量上传。

```bash
# ① 预热（任意能上公网的机器，用与构建相同的镜像，确保插件也齐全）
docker run --rm -v $PWD/src:/src -v /tmp/m2out:/m2 -w /src \
  <maven-image> mvn -B clean package -DskipTests -Dmaven.repo.local=/m2
# 注意必须带 clean：只跑 package 不会下载 maven-clean-plugin，
# 构建第一阶段解析它就会回落到公网、卡到超时

# ② 去掉仓库绑定标记，否则 mvn 认为本地构件来自别的仓库而重新下载
find /tmp/m2out -name _remote.repositories -delete

# ③ 增量上传（脚本先 HEAD 预检，已存在的跳过；仓库是 ALLOW_ONCE，重复部署会 400）
NEXUS_BASE=http://<nexus>:8081 NEXUS_USER=<user> NEXUS_PASS=<pass> \
  python3 upload-m2-to-nexus.py /tmp/m2out maven-releases
```

新增依赖时重复 ①③ 即可（②可选，只影响本地再跑）。若某次构建报 `... was not found`，
说明该构件还没进仓库，补传后再发一次。

- `BUILD_MAVEN_FALLBACK=<url>`：可选。设了就额外声明一个公网仓库做兜底
  （内网缺件时去取）。默认关闭——集群本来无外网，探公网只会白等几秒。
- `BUILD_CACHE_IMAGES`：已废弃（原「依赖缓存打成 docker 镜像」方案），留空。

## 本次部署记录

- 镜像：`ctmc-nexus-01:5000/ops-platform/ai-devops-backend:v1`（76.9MB）、`.../ai-devops-frontend:v1`（50.8MB）
- 数据库：172.16.111.49 `test` 库，已有 24 表、schema_migrations 到 v13，直接复用
- 管理员：沿用库中已有账号 `admin@qjjyc.com`
- 验证：`/` 200、`/healthz` ok、静态资源 200、`/api/auth/login` 200、`/api/auth/me` 200、47/48 节点 30080 均 200

## 常见问题

| 现象 | 原因 / 处理 |
| --- | --- |
| Pod `ImagePullBackOff` | 节点 `insecure-registries` 必须含 `ctmc-nexus-01:5000`；镜像引用要用域名而不是 IP |
| Pod `CrashLoopBackOff` + 配置校验失败 | 看 `kubectl logs`，按提示改 `ops-platform-env`，注意上面三个枚举值 |
| 页面白屏、`/api` 404 | 前端 nginx 反代的后端 Service 名/端口要对（`ai-devops-backend:8081`） |
| 终端连不上 | nginx 必须带 `Upgrade`/`Connection` 头，且 `proxy_read_timeout` 足够长 |
| `/ready` 不通过 | 后端连不上 172.16.111.49:3306；确认账号权限与 `MYSQL_DSN` |
| 登录后一刷新就回登录页 | 入口是 HTTP 但 cookie 带 `Secure`；设 `COOKIE_SECURE=false` 后重启后端 |
| 主机规格和机器实际不符 | 点一次「探测」：后端会读远端真实 OS / CPU / 内存并回写 |

## GitLab 触发流水线

已有 v19 数据库先执行 `sql/upgrade-19-to-20.sql`。通过后端运行环境配置
`PIPELINE_GITLAB_SECRET`、`PIPELINE_GITLAB_PROJECT_ID`（GitLab 数字项目 ID）和
`PIPELINE_GITLAB_PIPELINE_ID`。可用 `PIPELINE_GITLAB_REF` 指定分支或标签，
合并请求按目标分支过滤。GitLab Webhook 指向 `POST /api/v1/webhooks/gitlab`，
使用相同的 Secret，并启用所需的 Push、Tag Push 或 Merge Request 事件。

每个有效投递只创建一次执行。重复投递返回原执行 ID。
流水线可读取 `GITLAB_PROJECT_ID`、`GITLAB_EVENT`、`GITLAB_REF` 和 `GITLAB_COMMIT`。
有权限查看执行的用户可通过 `GET /api/pipeline-executions/{id}/logs` 下载文本日志，
用 `?step={stepKey}` 下载单步日志。

## 流水线 Kubernetes Job 与部署策略

设置 `PIPELINE_RUNNER_KUBECONFIG`（完整 kubeconfig）和
`PIPELINE_RUNNER_NAMESPACE`，启用独立执行命名空间。建议为该连接配置仅能在
执行命名空间创建、读取、删除 Job，以及读取 Pod 和 Pod 日志的身份。
Job 使用非 root 镜像，禁用 ServiceAccount Token 自动挂载，限制 CPU、内存和执行时间。

设置 `PIPELINE_RUNNER_IMAGE_MAVEN`、`PIPELINE_RUNNER_IMAGE_GRADLE`、
`PIPELINE_RUNNER_IMAGE_NPM`、`PIPELINE_RUNNER_IMAGE_UNIT_TEST`、
`PIPELINE_RUNNER_IMAGE_INTEGRATION_TEST`、`PIPELINE_RUNNER_IMAGE_SONARQUBE`、
`PIPELINE_RUNNER_IMAGE_BUILDKIT` 或 `PIPELINE_RUNNER_IMAGE_KANIKO` 来注册对应步骤。
这些是自包含任务镜像，入口负责命令、源码和工具配置。使用固定摘要可复现执行。
`image-build` 直接复用服务目录和现有构建适配器，输入包括 `serviceId`、`image`，
以及可选的 `branch`、`commit`、`clusterId`、`registryId`、`language`。

三个部署插件共用 `clusterId`、`namespace`、`deployment`、`image`，可选
`container`。目标 Deployment 和路由由部署环境预先配置。

- `deploy-rolling` 更新目标 Deployment，等待滚动更新完成。
- `deploy-canary` 更新独立的候选 Deployment，并按 `replicas` 设置其副本数。
  Service 选择稳定版和候选版的方式由集群配置决定，副本数不代表精确流量百分比。
- `deploy-blue-green` 等待候选 Deployment 就绪，再对 `service` 执行带条件的
  selector 切换，需要提供 `currentSelector`、`nextSelector`。回滚步骤交换两个
  selector，并指定旧 Deployment 及旧镜像摘要。

流水线定义编辑器允许拖动节点并保存位置。先选上游再选下游可新增依赖，
再次选择同一对节点可移除依赖。

步骤 input 字段可以用 `{"$var":"GITLAB_COMMIT"}` 引用执行变量，或用
`{"$output":"build.image"}` 引用直接依赖步骤的输出。将 `image-build`
的 image 输出交给部署步骤，即可沿用这次构建的镜像摘要。

同一机制也支持 `PIPELINE_RUNNER_IMAGE_HELM`、
`PIPELINE_RUNNER_IMAGE_ANSIBLE`、`PIPELINE_RUNNER_IMAGE_SSH`、
`PIPELINE_RUNNER_IMAGE_EMAIL` 和 `PIPELINE_RUNNER_IMAGE_WEBHOOK`。
这些镜像负责所需的工具和业务配置，平台统一跟踪 Job、日志和结果。

使用本地 Compose 时，在 `backend/.env.docker` 填写同名变量。多行 kubeconfig
可转成带内嵌证书的单行 JSON，API Server 地址需要能从应用容器访问。
任务镜像位于私有仓库时，把执行命名空间中已有的镜像拉取 Secret 名称填入
`PIPELINE_RUNNER_IMAGE_PULL_SECRET`，Runner 会把它添加到 Job 的 Pod 配置。

Runner 将步骤剩余超时写入 Job 的 `activeDeadlineSeconds`，最长 10 分钟。
步骤结束或取消时，Runner 按 Job UID 请求前台删除，以清理关联 Pod。
如果 Kubernetes 拒绝删除，步骤日志和后端日志会记录命名空间与 Job 名称，
便于管理员定位。执行命名空间应允许 Runner 删除它创建的 Job。

可通过 `PIPELINE_RUNNER_POD_PROFILE` 为独立 Runner 设置节点选择器、污点容忍和 CPU /
内存资源。未填写的资源字段沿用默认值，Kubernetes 校验资源数量及请求与限制的关系。
该配置由环境管理员设置，对此 Runner 的所有任务生效。

```dotenv
PIPELINE_RUNNER_POD_PROFILE='{"nodeSelector":{"pool":"ci"},"tolerations":[{"key":"dedicated","operator":"Equal","value":"ci","effect":"NoSchedule"}],"requests":{"cpu":"500m","memory":"512Mi"},"limits":{"cpu":"4","memory":"2Gi"}}'
```

`runner-rbac.example.yaml` 定义了独立 Runner 管理 Job、枚举 Pod 和读取日志所需的
命名空间权限。使用该示例时，把 Runner 命名空间配置为 `pipeline-builds`，并为
`PIPELINE_RUNNER_KUBECONFIG` 提供对应身份的凭据。任务容器的 ServiceAccount Token
自动挂载仍然关闭。

蓝绿切换会检查当前 Service selector、候选 Deployment 的 Pod 标签和实际
Pod 归属。切换后最多等待 20 秒，直到 Service 的 EndpointSlice 中至少有一个
就绪 Pod，且所有就绪端点都来自候选 Deployment。验证失败或执行被取消时，
Runner 尝试恢复原 selector，并且仅在 Service 仍使用本次候选 selector 时更新。
若验证阶段超时或发生并发切换，检查步骤日志中的恢复结果。

部署身份需要在目标命名空间读取 Service，列出 Pod、ReplicaSet 和 EndpointSlice，
并可 PATCH Service。这些权限属于部署身份，与独立构建 Runner 的权限分开配置。

### 流水线事件续传与日志导出

API 副本共享 MySQL 事件表。执行详情的 SSE 使用 `Last-Event-ID` 按事件编号分页
续传，其他副本写入的事件通过定时查询补读。日志下载按开始时的事件编号截止，
运行中也能下载一份有限的日志快照。执行摘要、步骤错误和审批结果仍可在详情页查看。

通过流水线配置声明为密钥的变量会在步骤日志、错误、插件输出和制品事件写入前
掩码。任务镜像应避免输出自行读取的凭据，平台只知道传入流水线的密钥值。
