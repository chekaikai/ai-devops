# 平台级 CI/CD 方案（不依赖外部 Jenkins）

> 目标：让平台自己完成「拉代码 → 构建 → 推镜像 → 部署到 K8s」，把 CI 从外部 Jenkins 手里接过来。

---

## 一、现状盘点：平台已经有什么、缺什么

### 已经真实可用（可直接复用）

| 能力 | 位置 | 说明 |
|------|------|------|
| K8s 部署 | `internal/deploy/k8s.go` + `internal/modules/k8s/client.go` | `SetImage` / `RolloutStatus` / `Restart` / `Scale`，纯 REST 直连 K8s API，不依赖 kubectl |
| K8s 集群纳管 | `internal/modules/k8s/*` | kubeconfig/token 解析、CA 解密、连通性测试、RBAC 错误提示 |
| 镜像仓库 | `internal/modules/registries/*` | Docker Registry V2 / Harbor 的 tag 查询、鉴权（Bearer scope / Basic）、`VerifyImage` |
| GitLab 集成 | `internal/modules/integrations/clients.go` | 已实现 `Projects` / `Branches` / `Commits`，能拿到 `PathWithNamespace` |
| 服务绑定信息 | `internal/modules/catalog/*` | `services` 表已有 `repo_url` / `runtime` / `jenkins_job` + 绑定表 `gitlab_project` / `default_branch` |
| 发布状态机 | `internal/modules/releases/*` | 会签、灰度、SSE 实时日志、回滚、重试、中断恢复，全部完整 |

### 缺的核心（也是本次要做的）

**「构建」这一步没有平台内实现。** 现在的流水线第 2 步只有两种结果：

1. 绑定了 Jenkins → 调真实 Jenkins（`jenkins/real.go`）
2. 没绑定 → 调 mock（`jenkins/mock.go`，约 4 秒假装 `BUILD SUCCESS`，**不产出任何镜像**）

所以「平台级 CI/CD」的缺口，本质是补一条平台自己的 Build 链路：

```
git clone → docker build → docker push →（后续 SetImage / Rollout / Verify 已有）
```

---

## 二、三种构建执行方式对比

构建要跑在某处，这决定整体架构。三种方案对比如下。

| 维度 | A. K8s 里跑 Kaniko 构建 Pod（推荐） | B. 后端本机 docker build | C. 独立构建机 / runner |
|------|------|------|------|
| 原理 | 平台在目标集群动态创建构建 Pod（Kaniko 容器），拉代码、build、push 镜像 | 平台后端进程直接 `exec` 调 `docker build && docker push` | 平台把任务下发给一台独立构建机，类似自建 runner |
| 是否依赖 Docker daemon | ❌ 不需要（Kaniko 无守护进程，rootless） | ✅ 必须，且要挂载 docker.sock | 视构建机而定 |
| 是否新增外部依赖 | 只需集群能拉 `gcr.io/kaniko-project/executor` 镜像 | 后端主机装 Docker | 需额外维护构建机 |
| 与现有架构契合度 | ✅ 极高：已有 K8s REST 客户端，加一个「创建 Pod」方法即可 | 中：后端会变重、有安全风险 | 低：多一套调度系统 |
| 安全 / 多租户 | ✅ 好：每个构建一个隔离 Pod，用完即删 | ❌ 差：后端进程拿到 docker.sock ≈ 宿主机 root | 中 |
| 内网 / 离线 | 需私有镜像仓库里有 Kaniko 镜像（可提前导入） | 无额外要求 | 无额外要求 |
| 实现成本 | 中：新增 build 模块 + 一个 Pod 模板 | 低：但生产不可取 | 高 |

**结论：选 A（Kaniko 构建 Pod）。** 它与平台「纯 REST 直连 K8s」的既有架构完全同构，安全边界清晰，且不引入 Docker daemon 依赖。B 只适合本机快速验证，不适合生产。

> 若集群暂时无法拉取 Kaniko 镜像，可降级为「后端 exec docker build」做 MVP（B 方案），但生产目标仍是 A。

---

## 三、目标架构（Kaniko 构建 Pod 方案）

```
用户点发布（关闭「跳过构建」）
        │
        ▼
发布 Runner（已有）
  第 1 步 制品校验 ──────────────── 已有
  第 2 步 构建（★ 新增实现）      ──► 平台 Build 引擎
        │                                │
        │                         1) 解析构建参数：
        │                              · 代码源（GitLab 集成 or 通用 repo_url + 凭据）
        │                              · 分支（default_branch / 发布单指定）
        │                              · Dockerfile 路径（仓库默认 / 服务覆盖）
        │                              · 目标镜像名 = 镜像仓库 + :version
        │                         2) 在目标集群创建 Kaniko Job/Pod：
        │                              · initContainer: git clone（带凭据）
        │                              · container: kaniko executor
        │                                --context=/workspace
        │                                --dockerfile=<path>
        │                                --destination=<registry>/<image>:<tag>
        │                         3) 轮询 Pod 状态 / 日志（复用 SSE，逐行推送）
        │                         4) 成功后删除 Pod
        │
  第 3 步 更新 K8s 工作负载 ───────── 已有（SetImage）
  第 4 步 等待滚动就绪 ────────────── 已有（RolloutStatus）
  第 5 步 服务健康检查 ────────────── 已有（Verify）
```

---

## 四、关键设计点

### 1. 代码源解析（满足「两者都要」）

优先级：**GitLab 集成绑定 > 通用 repo_url + 凭据**

- 服务绑定了 `gitlab_integration_id` + `gitlab_project`：用集成里的 GitLab Token 拼出带凭据的 clone URL。
- 未绑定：用 `services.repo_url`，若为私有仓库，需在服务上新增「git 访问凭据」字段（用户名/Token，加密落库，复用 `cryptox`）。
- 分支：发布单指定 > `default_branch` > `master`。

### 2. 构建参数（满足「两者结合」）

- 默认：仓库根目录 `Dockerfile`。
- 可覆盖：在服务上新增 `dockerfile_path`、`build_args`（key=value 列表）字段；发布单可临时覆盖。
- Runtime（`services.runtime`）仅作为默认构建参数的提示，不再承担实际构建（Kaniko 只看 Dockerfile）。

### 3. 镜像目标名

复用 `registries` 的 `ImageRepo(serviceKey)` + 发布单版本号，产出 `<host>/<project>/<serviceKey>:<version>`，与现有部署阶段的镜像地址完全对齐，`VerifyImage` 可继续复用。

### 4. 构建 Pod 模板（Kaniko）

- **initContainer**：用 `git clone` 镜像（如 `alpine/git`）拉代码到共享 emptyDir `workspace`，凭据通过 Secret 或命令行传入，用完即焚。
- **container**：`kaniko-project/executor`，挂载 workspace，配置 `--destination` 和镜像仓库凭据（Kaniko 从挂载的 docker config JSON 读，平台用已加密的 registry 凭据生成临时 Secret）。
- **RBAC**：构建 Pod 用平台纳管集群时的 ServiceAccount（需具备创建 Job/Pod 权限）。
- **生命周期**：`ttlSecondsAfterFinished` 或平台轮询完成后主动 `DELETE`，避免残留。
- **日志**：`GET /api/v1/namespaces/{ns}/pods/{name}/log?follow=true`，逐行写入现有 SSE `release.log` 事件，前端零改动即可看到构建实时日志。

### 5. 流水线接入（最小侵入）

- 在 `ports.Bundle` 增加一个 `Build` 能力接口（与现有 `Jenkins` / `Automation` 并列），或扩展 `Jenkins` 接口。
- `runner.go` 第 2 步 `stepBuild` 增加分支：服务未绑定 Jenkins 且平台开启「平台内构建」时，走新的 Build 引擎；仍绑定 Jenkins 时保持现状（渐进替换，不破坏已有用户）。
- `PipelineFor` 的阶段名「Jenkins 构建」在平台内构建时显示为「平台构建」，前端进度协议不变（仍是 5 步）。

### 6. 回滚 / 灰度 / 会签

全部复用现有状态机，构建环节不影响它们——构建只是替换了第 2 步的执行体。

---

## 五、落地路线（分阶段）

### 阶段 1：数据与配置（后端）
1. 新增迁移：`services` 表加 `dockerfile_path`、`build_args`、`git_credential`（加密）等字段。
2. `config` 增加平台构建开关（如 `PLATFORM_BUILD=kaniko` / `docker` / `off`）。
3. `ports` 定义 `Build` 接口。

### 阶段 2：Kaniko 构建引擎（后端核心）
4. `k8s/client.go` 增加 `CreateJob` / `CreatePod` / `PodLogs(follow)` / `DeletePod` 方法（纯 REST，沿用现有 httpx）。
5. 新增 `internal/adapters/build/` 包：组装 Kaniko Pod 模板、生成 registry/git Secret、轮询状态、透传日志。
6. `runner.go` 接入：`stepBuild` 分流到平台构建。

### 阶段 3：前端
7. `PublishDialog.vue` / 服务编辑页增加构建配置（Dockerfile 路径、构建参数、构建方式选择）。
8. `PipelineStages.vue` 阶段名适配「平台构建」。
9. 发布详情页展示构建实时日志（复用现有 SSE）。

### 阶段 4：验证
10. 单测：Pod 模板生成、代码源解析、镜像名拼接。
11. 集成：真实集群跑一次 Kaniko 构建，验证镜像进仓库、后续 SetImage/Rollout 全链路打通。

---

## 六、风险与注意事项

1. **Kaniko 镜像获取**：内网/离线集群需提前把 `kaniko-project/executor` 导入私有仓库，否则构建 Pod 无法启动。
2. **RBAC 权限**：纳管集群的 ServiceAccount 需有 Job/Pod 的 create/get/logs/delete 权限，README/文档需补充最小权限清单。
3. **凭据安全**：git 与 registry 凭据一律复用 `cryptox` 加密落库，仅在创建 Pod 时临时生成 Secret，构建完删除；日志不回显明文 Token。
4. **超时与幂等**：构建是长任务，遵循现有后台任务幂等与超时机制；进程重启后构建 Pod 由 `ttlSecondsAfterFinished` + 主动清理兜底。
5. **渐进替换**：保留 Jenkins 适配器，绑定了 Jenkins 的服务行为不变，避免一次性切库导致存量发布中断。

---

## 七、结论

平台距离「不依赖 Jenkins 的完整 CI/CD」只差**一条 Build 链路**，而部署、仓库、代码源信息、状态机全部就绪。推荐采用 **Kaniko 构建 Pod** 方案，分 4 个阶段落地，且全程渐进替换、不破坏现有 Jenkins 用户。
