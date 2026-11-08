# 平台内 CI/CD · 真实集群跑通验证手册 + RBAC 权限清单

> 目标：让平台**不依赖外部 Jenkins**，自己完成「拉代码 → 构建 → 推镜像 → 部署」全链路，并在真实 K8s 集群上跑通验证。
>
> 适用版本：本文档随「平台级 CI/CD（Kaniko 构建 Pod + 本机 docker build + 制品存储）」落地。

---

## 一、先理清两条构建链路（决定你要验证什么）

平台内构建引擎按**部署目标**自动分流，无需手动指定：

| 部署目标 | 制品类型 | 构建方式 | 构建执行环境 | 部署方式 |
|---|---|---|---|---|
| K8s | image | **Kaniko 构建 Pod** | K8s 集群（业务集群或独立构建集群） | `SetImage` / `RolloutStatus` |
| 虚拟机 | image | **本机 docker build** | 后端部署主机（需装 Docker） | SSH `docker pull && docker run` |
| 虚拟机 | jar / war | **本机 docker build + 导出制品** | 后端部署主机（需装 Docker） | SSH `curl "{{artifact}}"` 拉制品 |

- **K8s 目标**依赖真实集群 + Kaniko 镜像 + RBAC 权限（本文重点）。
- **虚拟机目标**不依赖 K8s，只要求后端主机装 Docker；jar/war 还需制品下载 URL 可达。

---

## 二、前置条件检查清单

| # | 检查项 | 验证命令 / 方法 | 说明 |
|---|---|---|---|
| 1 | 后端能访问 K8s API Server | `curl -k https://<api-server>/version` | 网络可达 |
| 2 | 集群已纳管到平台「K8s 集群」模块 | 平台界面 → K8s 集群 | 走 kubeconfig 或 token 均可，需**测试连通通过** |
| 3 | 集群能拉取 `KANIKO_IMAGE` | `docker pull gcr.io/kaniko-project/executor:latest`（在集群节点或镜像仓库侧确认） | 内网需提前 `docker pull` 后 `docker tag` + `docker push` 到私有仓库 |
| 4 | 集群能拉取 `BUILD_GIT_IMAGE` | 同上 | 默认 `alpine/git:latest` |
| 5 | 镜像仓库已纳管并可推送 | 平台「镜像仓库」模块 + 测试 tag 查询 | Kaniko 构建完成后要 push 到这里 |
| 6 | 服务已配置代码仓库 | 服务目录卡片有 `repoUrl` | 无仓库则平台构建自动回落原路径 |
| 7 | `PLATFORM_BUILD=kaniko` | 后端 `.env` | 开启平台内构建 |
| 8 | VM 目标时后端主机装 Docker | `docker version` | 仅虚拟机 image/jar/war 需要 |

---

## 三、.env 关键配置

```bash
# 平台内构建总开关：off 关闭，kaniko 开启（K8s→Kaniko，VM→docker build）
PLATFORM_BUILD=kaniko

# Kaniko 执行器镜像（内网需导入私有仓库后改地址）
KANIKO_IMAGE=gcr.io/kaniko-project/executor:latest
# git clone 用镜像
BUILD_GIT_IMAGE=alpine/git:latest
# 构建 Pod 运行命名空间
BUILD_NAMESPACE=default
# 单次构建超时
BUILD_TIMEOUT_MS=600000

# ── 独立构建集群（可选；K8s 目标的 Kaniko 构建专用，与业务集群隔离）──
# 二选一：填 kubeconfig（YAML，含 CA 与 SA Token），或 API Server + Token
BUILD_CLUSTER_KUBECONFIG=
BUILD_CLUSTER_API_SERVER=
BUILD_CLUSTER_TOKEN=
BUILD_CLUSTER_CA_CERT=
BUILD_CLUSTER_INSECURE=false

# ── 制品存储（VM + jar/war 用）──
ARTIFACT_DIR=./data/artifacts
```

> **注意**：`BUILD_CLUSTER_API_SERVER` 与 `BUILD_CLUSTER_TOKEN` 必须成对出现（config 启动校验会拦截），且 `PLATFORM_BUILD=kaniko` 时如果配了 API Server 却没配 Token 会直接启动失败。

---

## 四、RBAC 最小权限清单（Kaniko 构建 Pod）

平台对 K8s 的操作分两类，所需权限不同：

### 4.1 平台后端自身需要的权限（用于纳管 + 部署）

平台通过 ServiceAccount Token 调 K8s REST API，需要以下**最小**权限：

| 资源 | API 组 | 动词 | 用途（对应代码） |
|---|---|---|---|
| `deployments` | `apps/v1` | `get`, `list`, `patch` | `SetImage`（改镜像）、`RolloutStatus`（等滚动）、`Restart`、`Scale` |
| `pods` | `v1` | `get`, `list` | `Pods`、`JobPods`、读取部署状态 |
| `pods/log` | `v1` | `get` | `StreamLogs`（构建日志流式回传） |
| `namespaces` | `v1` | `get`, `list` | `Namespaces`（选命名空间） |
| `nodes` | `v1` | `get`, `list` | `Nodes`（纳管探活/监控大屏） |
| `events` | `v1` | `get`, `list` | `Events`（排查） |
| `jobs` | `batch/v1` | `create`, `get`, `list`, `delete` | `CreateJob` / `JobStatus` / `DeleteJob`（平台内构建） |
| `version` | — | `get` | `Ping` 探活（所有认证用户默认开放） |

> 如果使用**独立构建集群**（`BUILD_CLUSTER_*`），那么 `jobs` 的 create/delete 权限要授予给构建集群对应的 SA；而 `deployments`/`pods/log` 等部署权限授予给**业务集群**的 SA。二者可分开、互不越权。

### 4.2 构建 Pod 内部（Kaniko）需要的权限

Kaniko 构建 Job 本身**不调用 K8s API**（只做 `git clone` + `build` + `push`），因此构建 Pod 使用 `default` ServiceAccount 即可，**无需**额外 RBAC 授权。

> 若未来构建 Job 需要读写 K8s Secret（如挂载 docker config secret），再单独为该 SA 授权，当前实现用「凭据内嵌 destination」方案，无需 Secret。

### 4.3 参考 Role / ClusterRole YAML

**业务集群（部署 + 纳管）用 ClusterRole**（跨命名空间读 nodes / deployments）：

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: ops-platform-deployer
rules:
  - apiGroups: [""]
    resources: ["nodes", "namespaces", "events"]
    verbs: ["get", "list"]
  - apiGroups: ["apps"]
    resources: ["deployments"]
    verbs: ["get", "list", "patch"]
  - apiGroups: [""]
    resources: ["pods", "pods/log"]
    verbs: ["get", "list"]
```

**构建集群（仅 Kaniko 构建）用 Role（限定到构建命名空间）**：

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ops-platform-builder
  namespace: default   # 与 BUILD_NAMESPACE 一致
rules:
  - apiGroups: ["batch"]
    resources: ["jobs"]
    verbs: ["create", "get", "list", "delete"]
  - apiGroups: [""]
    resources: ["pods", "pods/log"]
    verbs: ["get", "list"]
```

对应 ServiceAccount + 绑定（以构建集群为例）：

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: ops-platform-builder
  namespace: default
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ops-platform-builder
  namespace: default
subjects:
  - kind: ServiceAccount
    name: ops-platform-builder
    namespace: default
roleRef:
  kind: Role
  name: ops-platform-builder
  apiGroup: rbac.authorization.k8s.io/v1
```

> 生成 SA Token 后，把 token 填到平台「K8s 集群」纳管表单（或 `BUILD_CLUSTER_TOKEN`），或把带该 SA 的 kubeconfig 粘进去。

---

## 五、真实集群跑通验证步骤（K8s + image 全链路）

### 步骤 0：准备一个最小可构建的 Demo 服务

在代码仓库根目录放一个 Dockerfile，例如：

```dockerfile
FROM alpine:3.19
RUN echo "hello ops-platform" > /hello.txt
CMD ["cat", "/hello.txt"]
```

在平台「服务目录」为该服务：
1. 填写 `repoUrl`（Git 地址，私有仓库可在「构建配置」里填 git 凭据）；
2. `runtime` 选任意值，`deployMode` 选 k8s，`artifactType` 选 `image`；
3. 在「K8s 集群」模块纳管一个真实集群并测试连通；
4. 在「镜像仓库」模块纳管一个可推送的仓库（Harbor / Docker Registry）。

### 步骤 1：开启平台内构建

改 `.env`：`PLATFORM_BUILD=kaniko`，重启后端。启动日志应出现：

```
平台内构建已开启  mode=kaniko+docker  namespace=default
```

### 步骤 2：发起一次「新建发布」

1. 服务目录 → 点该服务的「发布」；
2. 目标类型选 **K8s 集群**，选好命名空间 + 服务名（Deployment 名）；
3. 填版本号（如 `1.0.0`），**取消勾选「跳过构建」**；
4. 提交发布。

### 步骤 3：观察流水线第 2 步「构建」

在发布详情页的实时日志里，应依次看到：

```
构建目标集群：<集群名>（<clusterID>）
代码源：https://***@git.../repo.git（分支 master）
构建 Job default/build-xxx 已创建，等待调度
# ... Kaniko 构建日志 ...
构建成功，镜像已推送到 <registry>/<service>:1.0.0
```

同时可在集群上验证：

```bash
kubectl -n default get jobs   # 构建 Job（构建完会自动删除，需在构建中看）
kubectl -n default get pods   # 构建 Pod
kubectl -n default logs <pod> -c kaniko   # 独立看 Kaniko 日志
```

### 步骤 4：观察第 3~5 步「部署 → 滚动就绪 → 健康检查」

构建成功后，平台自动进入部署阶段：

1. `SetImage` 把 Deployment 的镜像改为刚构建的 `<registry>/<service>:1.0.0`；
2. `RolloutStatus` 等待 `observedGeneration == generation` 且 `readyReplicas == replicas`；
3. 健康检查（若配置了 `healthCheckUrl`）。

验证：

```bash
kubectl -n <ns> get deployment <name> -o jsonpath='{.spec.template.spec.containers[0].image}'
# 应等于刚构建推送的镜像 tag
```

### 步骤 5：端到端判定

- 发布单状态变为 `success`；
- 镜像仓库里出现 `<service>:1.0.0` 这个 tag；
- K8s 里 Deployment 的镜像已更新且 Pod Running。

---

## 六、虚拟机目标验证（image / jar / war）

> 虚拟机目标**不需要 K8s**，但要求后端部署主机已装 Docker，且后端进程能访问 docker daemon。

### 6.1 VM + image

1. 服务 `deployMode` 选 vm、`artifactType` 选 `image`；
2. 发布时目标类型选 **虚拟机**，选纳管主机，部署命令含 `{{image}}` 占位符（如 `docker run -d --name xxx {{image}}`）；
3. 提交发布，流水线第 2 步日志应显示 `构建方式：本机 Docker（docker build，供虚拟机部署）`；
4. 构建完成后 SSH 到 VM 执行 `docker pull && docker run`。

### 6.2 VM + jar / war

1. 服务 `artifactType` 选 `jar`（或 `war`）；
2. Dockerfile 里把制品放到约定路径（如 `/app/app.jar`），或让构建通过 build-arg 产出制品；
3. 发布时部署命令含 `{{artifact}}`（如 `curl -fsSL "{{artifact}}" -o /opt/app.jar`）；
4. 流水线第 2 步会额外执行 `docker create + docker cp` 导出制品，日志出现：
   ```
   制品已导出到 <ARTIFACT_DIR>/<serviceKey>/<version>.jar
   制品下载地址：/api/artifacts/<serviceKey>/<version>.jar?exp=...&sig=...
   ```
5. VM 上通过该签名 URL 拉取制品（**30 分钟内有效**，签名复用 `CREDENTIAL_KEY`）。

---

## 七、常见问题排查

| 现象 | 可能原因 | 排查动作 |
|---|---|---|
| 启动失败：`PLATFORM_BUILD ... 不合法` | 取值不是 `off`/`kaniko` | 检查 `.env` |
| 启动失败：`配置了 BUILD_CLUSTER_API_SERVER 时必须提供 TOKEN` | API Server 与 Token 未成对 | 补全 `BUILD_CLUSTER_TOKEN` |
| 构建阶段报 `未指定构建目标集群` | K8s 目标没配 `BUILD_CLUSTER_*` 且目标集群未纳管 | 纳管目标集群，或配独立构建集群 |
| 构建 Job 卡在 `Pending` | 集群无法拉取 `KANIKO_IMAGE` / `BUILD_GIT_IMAGE` | 内网镜像导入私有仓库，改 `.env` 地址 |
| `RBAC 权限不足：不能创建 Job` | 构建集群 SA 缺 `jobs` create 权限 | 按 4.3 补 Role + RoleBinding |
| `RBAC 权限不足：不能 patch deployments` | 业务集群 SA 缺 `deployments` patch 权限 | 按 4.3 补 ClusterRole |
| 构建成功但部署失败 | 镜像仓库凭据缺失 / tag 不匹配 | 检查「镜像仓库」纳管凭据与 `PushCredential` |
| VM 拉制品 403 | 签名 URL 过期（>30min）或被篡改 | 重新发布生成新 URL；确认 `CREDENTIAL_KEY` 未变 |
| VM 构建报 `docker: command not found` | 后端主机没装 Docker | 安装 Docker 或改用 K8s 目标 |

---

## 八、验证完成标准（Checklist）

- [ ] `PLATFORM_BUILD=kaniko` 后后端正常启动，日志含「平台内构建已开启」
- [ ] K8s 目标发布：构建日志完整、镜像推送到仓库、Deployment 镜像更新、发布单 `success`
- [ ] 构建 Job 构建完成后自动清理（`kubectl get jobs` 无残留）
- [ ] 构建日志全程可读，凭据未泄漏进日志（代码源显示 `***@`）
- [ ] 虚拟机 image 目标：本机 docker build → SSH docker run 全链路 success
- [ ] 虚拟机 jar/war 目标：制品导出 + 签名 URL 下载成功
- [ ] RBAC 权限为最小集，未使用 `cluster-admin`
