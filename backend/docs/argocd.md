# Argo CD 部署与使用（GitOps）

本文记录在本机 OrbStack Kubernetes 上部署 Argo CD 的完整过程，以及与现有 CI（Jenkins / 平台内构建）的分工方式。

## 一、Argo CD 是做什么的

Argo CD 是 Kubernetes 的 **GitOps 持续部署**工具：

- Git 仓库是唯一事实来源（Deployment / Service / ConfigMap 等清单都在 Git 里）；
- Argo CD 持续比对「Git 期望状态」与「集群实际状态」；
- 自动或手动把集群同步到 Git 的状态，支持回滚、漂移检测、多集群。

它**只负责部署**，不负责构建镜像。典型链路：

```
Git push → Jenkins / GitLab CI 构建镜像并推送 Harbor
        → 更新 Git 仓库里的 image tag（或 Helm values）
        → Argo CD 检测到变化，同步到 K8s 集群
```

## 二、当前实例

| 项 | 值 |
| --- | --- |
| 集群 | OrbStack 本机 K8s（v1.27.4） |
| 命名空间 | `argocd` |
| 版本 | Argo CD **v2.13.3** |
| 组件 | `argocd-server`、`argocd-repo-server`、`argocd-application-controller`、`argocd-applicationset-controller`、`argocd-notifications-controller`、`argocd-dex-server`、`argocd-redis`（7 个 Pod 全部 Running） |
| 访问方式 | `kubectl port-forward` 到 `https://127.0.0.1:18082` |
| 管理员 | `admin`，初始密码见 `argocd-initial-admin-secret` |
| 镜像来源 | `quay.io/argoproj/argocd:v2.13.3`、`ghcr.io/dexidp/dex:v2.41.1`、`redis:7.0.15-alpine` |

## 三、前置条件

1. `kubectl` 能访问目标集群（当前为 OrbStack 的 `orbstack` context）；
2. 集群节点能拉取以下镜像：
   - `quay.io/argoproj/argocd:v2.13.3`
   - `ghcr.io/dexidp/dex:v2.41.1`
   - `redis:7.0.15-alpine`（Docker Hub，已配镜像加速）
3. 能获取安装清单。`raw.githubusercontent.com` 在部分网络下不可达，可用本机代理下载：

```bash
curl -x http://127.0.0.1:17891 -sL \
  -o /tmp/argocd-install.yaml \
  https://raw.githubusercontent.com/argoproj/argo-cd/v2.13.3/manifests/install.yaml
```

> 生产环境建议把 `install.yaml` 纳入内部制品库或 Git 仓库，避免依赖外网。

## 四、安装步骤（本机已按此执行）

### 1. 创建命名空间

```bash
kubectl create namespace argocd
```

### 2. 应用安装清单

```bash
kubectl apply -n argocd -f /tmp/argocd-install.yaml
```

清单包含：CRD、ServiceAccount/RBAC、ConfigMap/Secret、Deployment、Service、NetworkPolicy，共 59 个资源。

### 3. 等待就绪

```bash
kubectl get pods -n argocd -w
```

7 个 Pod 全部 `Running` 即可。首次拉取 `quay.io/argoproj/argocd` 可能需要几分钟。

### 4. 获取初始管理员密码

```bash
kubectl -n argocd get secret argocd-initial-admin-secret \
  -o jsonpath='{.data.password}' | base64 --decode
```

用户名 `admin`。

## 五、访问

### 方式一：port-forward（当前使用）

```bash
kubectl port-forward svc/argocd-server -n argocd 18082:443 --address 127.0.0.1
```

浏览器打开 **https://127.0.0.1:18082**（自签证书，需点「继续访问」），用 `admin` + 上一步密码登录。

### 方式二：Ingress（生产推荐）

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: argocd-server
  namespace: argocd
  annotations:
    nginx.ingress.kubernetes.io/backend-protocol: "HTTPS"
spec:
  ingressClassName: nginx
  tls:
    - hosts: [argocd.example.com]
      secretName: argocd-tls
  rules:
    - host: argocd.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: argocd-server
                port:
                  number: 443
```

### 可选：安装 argocd CLI

```bash
# macOS
brew install argocd
# 或从 GitHub Releases 下载（网络受限时用代理）
```

登录：

```bash
argocd login 127.0.0.1:18082 --username admin --password '<密码>' --insecure
argocd app list
```

## 六、接入 Git 仓库

### 1. Gitee / GitLab（HTTPS + Token）

Argo CD 需要能访问代码仓库；私有仓库需配置凭据。

UI：`Settings → Repositories → Connect repo`，填写：

| 字段 | 示例 |
| --- | --- |
| Repository URL | `https://gitee.com/che-kaikai_admin/hello-backend.git` |
| Username | Gitee 用户名 |
| Password / Token | Gitee 个人访问令牌 |

或用 Secret（推荐纳入 GitOps）：

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: gitee-repo
  namespace: argocd
  labels:
    argocd.argoproj.io/secret-type: repository
stringData:
  type: git
  url: https://gitee.com/che-kaikai_admin/hello-backend.git
  username: che-kaikai_admin
  password: <Gitee Token>
```

### 2. 创建 Application

> 注意：`hello-docker`、`hello-backend` 仓库目前只有源码和 Dockerfile，**没有 K8s 清单**。Argo CD 需要一个包含 Deployment/Service 的仓库（或 Helm Chart）。可以新建 `hello-gitops` 仓库专门放清单。

示例：

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: hello-docker
  namespace: argocd
spec:
  project: default
  source:
    repoURL: https://gitee.com/che-kaikai_admin/hello-gitops.git
    targetRevision: main
    path: apps/hello-docker
  destination:
    server: https://kubernetes.default.svc
    namespace: test
  syncPolicy:
    automated:
      prune: true
      selfHeal: true
    syncOptions:
      - CreateNamespace=true
```

应用：

```bash
kubectl apply -f hello-docker-app.yaml
argocd app get hello-docker
```

### 3. 镜像更新方式（二选一）

1. **CI 改 Git**：Jenkins 构建推送后，更新 Git 里的 `image: ...:${VERSION}` 并提交；Argo CD 自动同步；
2. **Argo CD Image Updater**：额外部署 Image Updater，自动把 Harbor 新 tag 写回 Git 或直接更新集群（不推荐直接改集群，会绕开 Git）。

## 七、从 0 到 1 发布一个服务

以 `hello-docker` 为例，完整走一遍 GitOps 发布。核心原则：**CI 只构建推镜像，Argo CD 只认 Git 里的 K8s 清单**。

### 0. 先确认分工与命名空间

```
代码仓库（源码）──Jenkins 构建──> Harbor 镜像
Git 清单仓库（Deployment/Service）──Argo CD 同步──> K8s 集群
```

平台的「发布」与 Argo CD 不要同时管理同一个 Deployment，否则会互相覆盖。现有 `test` 命名空间已被平台管理，**建议 Argo CD 先用新命名空间**（如 `gitops-demo`）。

### 1. 准备一个可用镜像

```text
192.168.0.111/demo/hello-docker:20261115101216
```

端口约定：`hello-docker` 容器端口 **3000**，`hello-backend` 容器端口 **8080**。

### 2. 写 K8s 清单并提交

推荐单独的清单仓库（如 `hello-gitops`），也可以放在源码仓库的 `deploy/` 目录。

`deploy/deployment.yaml`：

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: hello-docker
  namespace: gitops-demo
  labels: { app: hello-docker }
spec:
  replicas: 1
  selector:
    matchLabels: { app: hello-docker }
  template:
    metadata:
      labels: { app: hello-docker }
    spec:
      containers:
        - name: hello-docker
          image: 192.168.0.111/demo/hello-docker:20261115101216
          ports:
            - containerPort: 3000
          readinessProbe:
            httpGet: { path: /, port: 3000 }
          resources:
            requests: { cpu: 100m, memory: 128Mi }
            limits: { cpu: 500m, memory: 256Mi }
```

`deploy/service.yaml`：

```yaml
apiVersion: v1
kind: Service
metadata:
  name: hello-docker
  namespace: gitops-demo
spec:
  selector: { app: hello-docker }
  ports:
    - port: 80
      targetPort: 3000
```

```bash
git add deploy
git commit -m "feat: add k8s manifests"
git push
```

### 3. 在 Argo CD 接入仓库

浏览器打开 `https://127.0.0.1:18082`，`Settings → Repositories → Connect repo`：

- URL：`https://gitee.com/che-kaikai_admin/hello-docker.git`
- 私有仓库填用户名 + Gitee Token

或用 Secret（见第六节）。

### 4. 创建 Application

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: hello-docker
  namespace: argocd
spec:
  project: default
  source:
    repoURL: https://gitee.com/che-kaikai_admin/hello-docker.git
    targetRevision: main
    path: deploy
  destination:
    server: https://kubernetes.default.svc
    namespace: gitops-demo
  syncPolicy:
    automated:
      prune: true
      selfHeal: true
    syncOptions:
      - CreateNamespace=true
```

```bash
kubectl apply -f hello-docker-app.yaml
```

### 5. 同步并验证

UI 点 **Sync**，或：

```bash
argocd app get hello-docker
argocd app sync hello-docker
kubectl get pods -n gitops-demo
```

访问（ClusterIP 用 port-forward）：

```bash
kubectl port-forward svc/hello-docker -n gitops-demo 18083:80
curl http://127.0.0.1:18083/
```

### 6. 日常发版与回滚

发版：

1. Jenkins 构建新版本并推送 Harbor，例如 `:20261116120000`；
2. 修改 Git 清单中的 image tag：
   ```yaml
   image: 192.168.0.111/demo/hello-docker:20261116120000
   ```
3. commit + push；
4. Argo CD 检测差异（默认 3 分钟，或手动 Sync）并滚动更新；
5. `kubectl rollout status -n gitops-demo deploy/hello-docker`。

回滚：
- Argo CD UI → Application → **History → Rollback**；或
- Git revert 到上一个清单提交（推荐，Git 是唯一事实来源）。

### 7. 让 CI 自动更新镜像 tag（可选）

Jenkins 构建成功后追加：

```bash
git clone https://<user>:<token>@gitee.com/che-kaikai_admin/hello-gitops.git
cd hello-gitops
sed -i '' "s#image: .*hello-docker:.*#image: $IMAGE:$VERSION#" apps/hello-docker/deployment.yaml
git commit -am "release $VERSION"
git push
```

Argo CD 会自动同步。更规范的做法是 Argo CD Image Updater，或只更新 Helm values 文件。

### 8. 平台发布 vs Argo CD

| 方式 | 操作 | 适合 |
| --- | --- | --- |
| 平台发布 | 平台点「发布」，触发 Jenkins/构建 → 平台部署 | 需要平台审批、回滚、审计 |
| Argo CD | 改 Git 里的 image tag | GitOps、多环境、漂移检测 |

两者**只选一个**管理同一个 Deployment。选 Argo CD 时：平台里解绑该服务的 Jenkins、K8s kubeconfig 降为只读。

### 9. 这一步的常见坑

- **命名空间冲突**：不要直接接管 `test` 里平台创建的 Deployment，先用 `gitops-demo`；
- **镜像 tag 不存在**：同步成功但 Pod `ImagePullBackOff`，检查 Harbor 是否有该 tag、节点是否信任 Harbor；
- **私有仓库拉取失败**：Application 报 `ComparisonError`，看 `argocd-repo-server` 日志，补仓库凭据；
- **自动同步误删**：`prune: true` 会删除 Git 中已移除的资源，生产先设 `prune: false` 观察；
- **自签证书**：CLI 加 `--insecure`，浏览器手动信任。

## 八、与平台 / Jenkins 的分工

当前测试环境有两种模式，**不要同时启用**，否则会出现“平台部署一次、Argo CD 又同步回去”的冲突：

| 模式 | 构建 | 部署 | 平台角色 |
| --- | --- | --- | --- |
| A. 平台全权 | 平台触发 Jenkins / Kaniko | 平台更新 Deployment | 发布、审批、回滚 |
| B. GitOps（推荐长期） | Jenkins / GitLab CI | Argo CD 同步 Git | 只读：集群状态、服务台账 |

选 B 时：
- 平台里**解绑** Jenkins 集成，避免平台发布触发构建和部署；
- 平台 K8s kubeconfig 降为只读（get/list/watch）；
- 平台仍可用于查看 Pod、日志、容量。

## 九、常用命令

```bash
kubectl get applications -n argocd
kubectl get pods -n argocd
kubectl logs -n argocd deploy/argocd-server -f

# 手动同步 / 回滚
argocd app sync hello-docker
argocd app rollback hello-docker <历史ID>
argocd app history hello-docker

# 重启 server
kubectl rollout restart -n argocd deploy/argocd-server
```

## 十、升级与卸载

### 升级
```bash
# 备份 Application / Secret
kubectl get applications -n argocd -o yaml > argocd-apps-backup.yaml
kubectl get secrets -n argocd -o yaml > argocd-secrets-backup.yaml

# 下载新版本 install.yaml（替换版本号）
kubectl apply -n argocd -f argocd-install-<新版本>.yaml
```

### 卸载
```bash
kubectl delete -n argocd -f /tmp/argocd-install.yaml
kubectl delete namespace argocd
```

> 卸载不会删除 Application 管理的业务资源；如需清理，先删除 Application 并确认 `prune` 行为。

## 十一、常见问题

| 现象 | 原因 / 处理 |
| --- | --- |
| `ImagePullBackOff` 拉 `quay.io/...` | 节点无法访问 quay.io；配置镜像同步/代理，或把镜像导入内网 Harbor 后改 install.yaml 的 image |
| 下载 install.yaml 返回 000 | `raw.githubusercontent.com` 不可达；用本机代理 `curl -x`，或从内部制品库获取 |
| 浏览器提示证书不受信任 | port-forward 使用自签证书，手动信任即可；生产用 Ingress + 可信证书 |
| 登录报 `invalid username/password` | 密码取错（初始密码只在首次安装生成）；可重置：`argocd account update-password` |
| Application `ComparisonError` / `Unknown` | 仓库地址、分支、路径或凭据错误；看 `argocd-repo-server` 日志 |
| `OutOfSync` 但集群没变化 | 自动同步未开启，或目标命名空间/资源被其他控制器修改；检查 syncPolicy 与 events |
| 与平台发布冲突（镜像被改回） | 平台部署和 Argo CD 同时管理同一 Deployment；二选一，或把平台 kubeconfig 降为只读 |
| 自签证书下 CLI 报 x509 | 加 `--insecure`（仅测试） |

## 十二、安全建议

1. 首次登录后立即修改 admin 密码，并删除 `argocd-initial-admin-secret`；
2. 生产使用 Ingress + 可信证书，不要长期用 port-forward；
3. 接入 SSO（Dex / OIDC），按团队配置 RBAC（`argocd-rbac-cm`）；
4. Git 仓库 Token 使用只读、最小权限账号，放 Secret，不要提交到 Git；
5. 保留默认 NetworkPolicy，限制 argocd 命名空间访问；
6. 生产不要把 Argo CD 暴露到公网，或至少加 IP 白名单/WAF。
