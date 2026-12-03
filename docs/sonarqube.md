# SonarQube 代码质量分析部署方案

## 一、目标与范围

为平台纳管的服务提供统一的代码质量门禁：

- 静态扫描：Bug、漏洞、代码异味、重复率、复杂度；
- 覆盖率：接入 JaCoCo / coverage.py / lcov 等报告；
- 质量门禁：不达标时 Jenkins 流水线失败，阻止发布；
- 结果集中查看：SonarQube 项目页 + Jenkins 构建页。

本方案覆盖 **单机 Docker Compose 部署 SonarQube + PostgreSQL**，以及 **Jenkins 接入扫描**。

## 二、架构

```
开发者 push
   │
   ▼
Jenkins Job ──► SonarScanner ──► SonarQube :9000
   │                                  │
   │◄──── Quality Gate Webhook ───────┘
   ▼
构建成功/失败 ──► 平台发布单
```

组件：

| 组件 | 版本建议 | 说明 |
| --- | --- | --- |
| SonarQube Community Build | 最新 LTS/Community | Web + 计算引擎 + Elasticsearch |
| PostgreSQL | 16 | SonarQube 元数据 |
| SonarScanner | 5.x / 6.x | CI 或本地扫描器 |

## 三、资源与前置条件

- Docker 24+ / Docker Compose v2；
- **内存 ≥ 4GB**（SonarQube 建议 2–4GB，PostgreSQL 512MB）；当前 Docker VM 只有 4GB，建议扩到 **8GB** 再与 Harbor/Jenkins 并行；
- Apple Silicon 注意：官方 `sonarqube` 镜像目前以 **linux/amd64** 为主，M 系列芯片会走模拟，启动和扫描较慢；生产建议放 x86 Linux；
- 端口：`9000`（Web）、`5432`（仅容器内，不对宿主机暴露）。

## 四、部署步骤

### 1. 目录

```bash
mkdir -p ~/sonarqube/{data,extensions,logs,postgres}
cd ~/sonarqube
```

### 2. docker-compose.yml

```yaml
name: sonarqube

services:
  db:
    image: postgres:16
    container_name: sonarqube-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: sonar
      POSTGRES_PASSWORD: ${SONAR_DB_PASSWORD:-Sonar@12345}
      POSTGRES_DB: sonar
    volumes:
      - ./postgres:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U sonar -d sonar"]
      interval: 10s
      timeout: 5s
      retries: 10

  sonarqube:
    image: sonarqube:community
    # Apple Silicon 如拉不到 arm64，取消下一行注释走模拟：
    # platform: linux/amd64
    container_name: sonarqube
    restart: unless-stopped
    depends_on:
      db:
        condition: service_healthy
    ports:
      - "127.0.0.1:9000:9000"
    environment:
      SONAR_JDBC_URL: jdbc:postgresql://db:5432/sonar
      SONAR_JDBC_USERNAME: sonar
      SONAR_JDBC_PASSWORD: ${SONAR_DB_PASSWORD:-Sonar@12345}
      # 仅本地开发可关闭 ES 启动检查；生产不要设置
      SONAR_ES_BOOTSTRAP_CHECKS_DISABLE: "true"
    volumes:
      - ./data:/opt/sonarqube/data
      - ./extensions:/opt/sonarqube/extensions
      - ./logs:/opt/sonarqube/logs
    ulimits:
      nofile:
        soft: 131072
        hard: 131072
      nproc:
        soft: 8192
        hard: 8192
```

`.env`：

```bash
SONAR_DB_PASSWORD=Sonar@12345
```

### 3. 调整内核参数

Elasticsearch 要求 `vm.max_map_count ≥ 262144`。

Docker Desktop / OrbStack 在 Linux VM 内执行：

```bash
docker run --rm --privileged alpine sysctl -w vm.max_map_count=262144
```

或在 OrbStack 的 Linux 环境执行：

```bash
orbctl run sudo sysctl -w vm.max_map_count=262144
```

### 4. 启动与初始化

```bash
docker compose up -d
docker compose logs -f sonarqube   # 等 "SonarQube is operational"
```

访问 http://127.0.0.1:9000 ：

- 初始账号：`admin` / `SonarQube@12345`
- 首次登录必须修改密码；
- 创建项目：Projects → Create Project → 填 `hello-backend`；
- 生成 Token：My Account → Security → Generate Token（类型选 Project Analysis Token）。

### 5. 验证

```bash
curl -fsS http://127.0.0.1:9000/api/system/status
# {"status":"UP",...}
```

## 五、Jenkins 接入

### 1. Jenkins 配置

1. 安装插件：**SonarQube Scanner**；
2. Manage Jenkins → System → SonarQube servers：
   - Name：`SonarQube`
   - Server URL：`http://host.docker.internal:9000`（Jenkins 容器访问宿主机）
   - Server authentication token：添加 Secret text（SonarQube 生成的 Token）；
3. Global Tool Configuration → SonarQube Scanner：自动安装 `sonar-scanner`。

### 2. Pipeline 片段

```groovy
stage('SonarQube Scan') {
  steps {
    withSonarQubeEnv('SonarQube') {
      sh '''
        sonar-scanner \
          -Dsonar.projectKey=hello-backend \
          -Dsonar.projectName=hello-backend \
          -Dsonar.sources=. \
          -Dsonar.exclusions=**/node_modules/**,**/dist/**,**/*.min.js
      '''
    }
  }
}

stage('Quality Gate') {
  steps {
    timeout(time: 5, unit: 'MINUTES') {
      waitForQualityGate abortPipeline: true
    }
  }
}
```

### 3. 质量门禁回传

Jenkins 地址对 SonarQube 容器可见：

- SonarQube → Administration → Configuration → Webhooks；
- Name：`jenkins`；
- URL：`http://host.docker.internal:18080/sonar-webhook/`（Jenkins 端口映射为 18080）。

> `waitForQualityGate` 依赖 webhook 回传；没有 webhook 时只能轮询或超时。

### 4. 覆盖率（可选）

- Java/Maven：`jacoco-maven-plugin` 生成 `target/site/jacoco/jacoco.xml`，Sonar 参数 `-Dsonar.coverage.jacoco.xmlReportPaths=...`；
- Python：`pytest --cov --cov-report=xml`，`-Dsonar.python.coverage.reportPaths=coverage.xml`；
- 前端：`vitest --coverage` 生成 `lcov.info`，`-Dsonar.javascript.lcov.reportPaths=coverage/lcov.info`。

## 六、与现有平台的衔接

第一阶段（本方案）：

- Jenkins 扫描 + 质量门禁；
- 平台发布单照常触发 Jenkins，门禁失败则构建失败，发布单失败。

第二阶段（可选）：

- 平台新增「代码质量」菜单，调用 SonarQube Web API 展示项目评分、Bug/漏洞数、覆盖率；
- 发布单详情展示本次扫描的质量门禁结果。

## 七、运维

```bash
cd ~/sonarqube
docker compose ps
docker compose logs -f sonarqube
docker compose restart sonarqube
docker compose down          # 数据保留在 ./data ./postgres
```

备份：

```bash
docker exec sonarqube-db pg_dump -U sonar sonar > sonar-$(date +%F).sql
tar czf sonar-data-$(date +%F).tar.gz -C ~/sonarqube data extensions
```

升级：

1. 备份数据库与 data/extensions；
2. 修改镜像 tag；
3. `docker compose up -d`；
4. 只能逐个大版本升级，升级后访问 `/setup` 完成数据库迁移。

## 八、安全建议

1. 修改 admin 默认密码；
2. Token 按项目最小权限发放，定期轮换；
3. 生产用 Nginx/Ingress 加 HTTPS，不要直接暴露 9000；
4. PostgreSQL 不暴露宿主机端口；
5. 定期备份数据库与插件目录。

## 九、验收清单

- [ ] `http://127.0.0.1:9000` 可登录，admin 密码已改
- [ ] 创建项目并生成 Token
- [ ] Jenkins 能执行 `sonar-scanner` 并上传分析
- [ ] SonarQube 项目页出现扫描结果
- [ ] Quality Gate Webhook 能回调 Jenkins
- [ ] 门禁失败时 Jenkins 构建失败
- [ ] 数据目录、数据库备份可用
