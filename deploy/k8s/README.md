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
| `db-init.sh` | 49 上初始化 schema（库已有表则跳过） |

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
# 1. 镜像仓库拉取凭据
kubectl -n ai-devops create secret docker-registry nexus-cred \
  --docker-server=ctmc-nexus-01:5000 --docker-username=admin --docker-password=<nexus密码>

# 2. 运行时配置（值见 20-secret-env.example.yaml）
kubectl -n ai-devops create secret generic ops-platform-env \
  --from-env-file=ops-platform.env --dry-run=client -o yaml | kubectl apply -f -

# 3. 数据库 schema（库为空时执行；已有表则跳过）
bash db-init.sh

# 4. 应用负载
kubectl apply -f 00-namespace.yaml -f 10-pvc.yaml -f 30-backend.yaml -f 31-frontend.yaml

# 5. 空库时创建管理员（已有 users 会跳过）
kubectl apply -f 40-seed-admin-job.yaml
```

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
