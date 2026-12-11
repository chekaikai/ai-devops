# Jenkins 测试环境部署与平台对接

本文记录本机测试 Jenkins 的实际部署方式、任务约定、平台对接步骤与常见问题。

> 这是**测试环境**：弱密码、关闭 CSRF、挂载宿主机 Docker socket、只监听 127.0.0.1，不要暴露到公网，也不要直接用于生产。

## 一、当前实例

| 项 | 值 |
| --- | --- |
| 容器名 | `jenkins-test` |
| 镜像 | `docker.1ms.run/jenkins/jenkins:lts`（Jenkins 2.580.2） |
| 访问地址 | `http://127.0.0.1:18080`（只绑定本机回环） |
| 管理员 | `admin` / `admin123` |
| 数据目录 | `运维管理平台/.jenkins-test`（挂载到容器 `/var/jenkins_home`） |
| 插件 | 无（基础镜像 + 免向导模式，只支持 Freestyle 任务） |
| CSRF | 已关闭（方便平台用用户名/密码调用 REST API） |
| Docker | 挂载宿主机 `/var/run/docker.sock`，容器内已放 docker CLI（27.5.1） |
| Harbor 凭据 | `/root/.docker/config.json` 与 `/var/jenkins_home/.docker/config.json` |
| Gitee 凭据 | `/var/jenkins_home/.git-credentials` + `git config --global credential.helper store` |
| 平台集成 | 「本地测试 Jenkins」，`http://127.0.0.1:18080`，admin/admin123 |
| 测试任务 | `hello-docker`（main/dev）、`hello-backend`（main） |

## 二、为什么是 Freestyle 任务

官方 `jenkins/jenkins:lts` 镜像**不自带 Pipeline 插件**；初始化向导被关闭后不会自动安装插件，Update Center 的访问也依赖外网。

因此测试环境用 **Freestyle 任务 + Shell 构建步骤**，只依赖：

- 容器内 `git`
- 容器内 `docker` CLI（从 `docker:27-cli` 镜像中拷贝）
- 挂载的宿主机 Docker socket

如果后续需要 Pipeline（Jenkinsfile、多阶段、并行），需要联网安装 `workflow-aggregator`、`git` 等插件，或改用带插件的镜像。

## 三、部署步骤

### 1. 准备数据目录与初始化脚本

```bash
cd "运维管理平台"
mkdir -p .jenkins-test/init.groovy.d
```

`init.groovy.d/security.groovy`：创建管理员并启用登录：

```groovy
import jenkins.model.Jenkins
import hudson.security.HudsonPrivateSecurityRealm
import hudson.security.FullControlOnceLoggedInAuthorizationStrategy

def instance = Jenkins.get()
if (!(instance.getSecurityRealm() instanceof HudsonPrivateSecurityRealm)) {
  def realm = new HudsonPrivateSecurityRealm(false)
  realm.createAccount('admin', 'admin123')
  instance.setSecurityRealm(realm)
  def strategy = new FullControlOnceLoggedInAuthorizationStrategy()
  strategy.setAllowAnonymousRead(false)
  instance.setAuthorizationStrategy(strategy)
  instance.save()
}
```

`init.groovy.d/csrf.groovy`：测试环境关闭 CSRF，否则平台 POST 会被 403：

```groovy
import hudson.security.csrf.GlobalCrumbIssuerConfiguration
GlobalCrumbIssuerConfiguration.DISABLE_CSRF_PROTECTION = true
```

### 2. 启动容器

```bash
docker run -d --name jenkins-test --user root \
  -p 127.0.0.1:18080:8080 \
  -v "$PWD/.jenkins-test:/var/jenkins_home" \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -e JAVA_OPTS="-Djenkins.install.runSetupWizard=false" \
  docker.1ms.run/jenkins/jenkins:lts
```

等待启动：

```bash
until curl -sf -u admin:admin123 http://127.0.0.1:18080/api/json >/dev/null; do sleep 2; done
```

### 3. 放入 docker CLI

```bash
docker pull -q docker.1ms.run/library/docker:27-cli
docker rm -f dcli 2>/dev/null
docker create --name dcli docker.1ms.run/library/docker:27-cli
docker cp dcli:/usr/local/bin/docker /tmp/docker-cli
docker rm dcli
docker cp /tmp/docker-cli jenkins-test:/usr/local/bin/docker
docker exec -u root jenkins-test chmod +x /usr/local/bin/docker
docker exec -u root jenkins-test docker --version
```

> 容器重建后需要重新拷贝；`docker restart` 不会丢失。

### 4. 配置 Harbor 推送凭据

```bash
# 生成 docker config（auth = base64("admin:<Harbor密码>")）
python3 - <<'PY'
import base64, json, re, pathlib
text = pathlib.Path.home().joinpath('harbor-install/harbor.yml').read_text()
pw = re.search(r'^harbor_admin_password:\s*(\S+)', text, re.M).group(1)
auth = base64.b64encode(f'admin:{pw}'.encode()).decode()
pathlib.Path('/tmp/jenkins-docker-config.json').write_text(
    json.dumps({"auths": {"192.168.0.111": {"auth": auth}}}))
PY

docker exec -u root jenkins-test mkdir -p /root/.docker /var/jenkins_home/.docker
docker cp /tmp/jenkins-docker-config.json jenkins-test:/root/.docker/config.json
docker cp /tmp/jenkins-docker-config.json jenkins-test:/var/jenkins_home/.docker/config.json
```

### 5. 配置 Gitee 凭据（私有仓库必需）

```bash
TOKEN=<Gitee 个人访问令牌>
docker exec -u root -e HOME=/var/jenkins_home jenkins-test sh -c "
  git config --global credential.helper store
  printf 'https://<Gitee用户名>:%s@gitee.com\n' '$TOKEN' > /var/jenkins_home/.git-credentials
  chmod 600 /var/jenkins_home/.git-credentials
"
```

验证：

```bash
docker exec -u root -e HOME=/var/jenkins_home jenkins-test \
  sh -c 'rm -rf /tmp/t && git clone --depth 1 https://gitee.com/<用户>/hello-backend.git /tmp/t && ls /tmp/t'
```

> 也可以安装 Git 插件后配置 Username/Token 凭据，把 token 从文件挪到 Jenkins 凭据库；当前测试环境为了零插件采用了 credential store。

## 四、任务设计（重要约定）

### 4.1 任务名
**任务名必须等于平台里的服务 key**（如 `hello-docker`、`hello-backend`）。平台绑定 Jenkins 后只按服务 key 触发任务，绑定记录里没有“任务名”字段。

### 4.2 参数
平台触发时会传：

| 参数 | 来源 | 说明 |
| --- | --- | --- |
| `VERSION` | 发布单版本号 | 必须作为镜像 tag |
| `ENV` | 发布环境 | 一般用于日志/条件 |
| `BRANCH` | 发布单分支 | 任务里的 BRANCH 参数需为 Choice/String |
| `IMAGE` | 任务默认值 | 目标镜像地址（不含 tag） |

### 4.3 构建产物契约
任务必须把镜像打成：

```
$IMAGE:$VERSION
```

平台部署时使用的镜像就是 `IMAGE:VERSION`。**如果任务只推 `latest` 或别的 tag，平台部署会 ImagePullBackOff。**

### 4.4 示例（hello-docker）

参数：

| 名称 | 类型 | 默认值 |
| --- | --- | --- |
| `VERSION` | String | `jenkins-test` |
| `ENV` | String | `prd` |
| `BRANCH` | Choice | `main`, `dev` |
| `IMAGE` | String | `192.168.0.111/demo/hello-docker` |

构建步骤：

```bash
set -e
echo "version=$VERSION env=$ENV branch=$BRANCH image=$IMAGE"
rm -rf /tmp/src
git clone --depth 1 -b "$BRANCH" https://gitee.com/che-kaikai_admin/hello-docker.git /tmp/src
docker build -t "$IMAGE:$VERSION" /tmp/src
docker push "$IMAGE:$VERSION"
```

`hello-backend` 同理，仓库换成私有仓库、`IMAGE` 换成 `192.168.0.111/demo/hello-backend`。

## 五、平台侧接入

### 1. 新增 Jenkins 集成
平台「Jenkins/GitLab」→ 新增：

| 字段 | 值 |
| --- | --- |
| 类型 | Jenkins |
| 名称 | 本地测试 Jenkins |
| 地址 | `http://127.0.0.1:18080` |
| 用户名 | `admin` |
| Secret | `admin123`（测试环境；生产用 API Token） |
| 校验 TLS | 否（HTTP） |

测试连接应返回 Jenkins 版本（当前 2.580.2）。

### 2. 绑定服务
服务目录 → 服务 → 绑定 → 选择该 Jenkins 集成，保存。
绑定后该服务发布会**优先走 Jenkins**，不再使用平台内 Kaniko。

### 3. 平台触发流程
1. 平台创建/审批发布单；
2. `POST /job/{serviceKey}/buildWithParameters?VERSION=...&ENV=...&BRANCH=...`；
3. 解析队列项 → 构建号；
4. 轮询构建状态并流式输出日志；
5. 构建成功后部署 `IMAGE:VERSION`；
6. 更新 Deployment、等待 rollout、健康检查。

### 4. 相关平台修复（已落地）
- 之前平台没把发布单分支传给 Jenkins，导致 Choice 参数报 `Illegal choice for parameter BRANCH`；现在会传 `BRANCH`；
- Jenkins 返回绝对队列地址（`http://host/queue/item/N/`），平台之前按相对路径解析会超时；现已兼容绝对/相对；
- 队列项被快速消费（404）时回退读取 `lastBuild`；
- 队列等待超时从 20s 放宽到 60s。

## 六、验证记录

| 服务 | 发布版本 | Jenkins 构建 | 结果 |
| --- | --- | --- | --- |
| hello-docker | `20261115101216` | `#6` | 5 个阶段全部 success，镜像部署成功 |
| hello-backend | 自动版本 | `#1` | 私有仓库 clone 成功，构建、推送、部署成功 |

可在平台发布详情看到「触发 Jenkins 任务 / 构建号 #N」，以及 Jenkins 控制台日志。

## 七、常见问题

| 现象 | 原因 / 处理 |
| --- | --- |
| 平台发布报 `HTTP 500 Illegal choice for parameter BRANCH` | 平台没传 BRANCH 或传了空值；确认任务有 `BRANCH` 参数、平台已修复传参 |
| 平台发布报「队列等待超时（60s）」 | Jenkins 没有空闲执行器、任务串行且上一个卡住、或队列地址解析问题；先看 `/queue` 与 `/computer` |
| 任务 clone 失败 `could not read Username` | 私有仓库缺少 Gitee 凭据；配置 credential store 或 Git 插件凭据 |
| `docker: command not found` | 容器重建后 CLI 丢失；重新执行第三节第 3 步 |
| `docker push` 401 | Harbor 凭据未写入 `/root/.docker` 或 `/var/jenkins_home/.docker` |
| Pod `ImagePullBackOff` | 任务推的 tag 与 `$VERSION` 不一致，或 Harbor/节点网络/证书问题 |
| 在 Jenkins 点 Build Now 没部署 | 正常：Jenkins 只负责构建推送，部署必须从平台触发 |
| 需要分支下拉但是静态列表 | 当前用 Choice 参数；要动态分支需安装 Git Parameter 插件并配置 Gitee 仓库与凭据 |
| Jenkins 页面没有 Pipeline 类型 | 镜像未安装插件；改用 Freestyle，或联网安装 `workflow-aggregator` |

## 八、备份、重建与清理

### 备份
```bash
tar czf jenkins-test-home-$(date +%F).tar.gz -C "运维管理平台" .jenkins-test
```

### 重建（数据保留）
```bash
docker rm -f jenkins-test
# 重新执行第三节 2~5 步（容器、docker CLI、docker config、git 凭据）
# 任务与构建历史在 .jenkins-test 中，自动恢复
```

### 彻底清理
```bash
docker rm -f jenkins-test
rm -rf "运维管理平台/.jenkins-test"
```

## 九、安全与生产建议

1. **仅测试**：改掉 `admin123`，恢复 CSRF，不要把 18080 暴露到公网；
2. **不要用 root + docker.sock 跑生产 Jenkins**：生产应使用独立 agent 或 Kaniko/BuildKit，按最小权限配置；
3. **凭证**：生产用 Jenkins Credentials + API Token，不要在任务脚本里写 token；
4. **HTTPS**：平台集成地址使用 `https://jenkins.example.com`，并开启 TLS 校验；
5. **权限**：Jenkins 需要的最小权限是「构建任务 + 读取构建状态/日志」，部署权限应交给独立的部署任务或 GitOps；
6. **高可用**：Jenkins 主节点不要跑构建，使用动态 agent（K8s plugin）承载构建负载。

## 十、与「外部 CI 全权发布」的关系

如果希望 Jenkins + GitLab/Gitee **完全脱离平台发布**：

- 平台里不要绑定 Jenkins 集成、不要点发布；
- 在 Jenkins 任务里补充 `kubectl set image` / `helm upgrade`，或用 Argo CD 做 GitOps；
- 平台只保留只读集群纳管与服务台账，K8s kubeconfig 降为只读；
- 平台当前没有“外部发布回写/只记录不执行”的能力，需要后续开发。
