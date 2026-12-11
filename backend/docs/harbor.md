# Harbor 部署与运维

本文记录本机测试环境 Harbor 的实际部署方式，以及迁移到生产时的配置、备份与排障要点。

## 一、当前实例

| 项 | 值 |
| --- | --- |
| 版本 | Harbor 2.11.0（`goharbor/*:v2.11.0`） |
| 安装目录 | `~/harbor-install` |
| 访问地址 | `http://192.168.0.111`（HTTP，80 端口） |
| 数据目录 | `~/harbor/data`（由 `harbor.yml` 的 `data_volume` 指定） |
| 管理账号 | `admin`，密码见 `~/harbor-install/harbor.yml` 的 `harbor_admin_password`（生产必须修改） |
| 项目 | `demo`（业务镜像）、`library`（默认公共项目） |
| 健康检查 | `GET /api/v2.0/health`，全部组件 `healthy` |
| 平台接入 | 镜像仓库「本地 Harbor」，URL `http://192.168.0.111`，project `demo`，`insecureTls=true` |

> 当前 Harbor 使用 HTTP + IP 作为 hostname，仅适合内网测试。生产请使用域名 + HTTPS 证书。

## 二、组件与目录

Harbor 由 9 个容器组成：

```
harbor-core        API / 业务逻辑
harbor-portal      Web UI
harbor-jobservice  异步任务（复制、GC、扫描）
harbor-db          PostgreSQL（库名 registry）
harbor-log         日志收集（127.0.0.1:1514）
redis              缓存 / 会话
registry           Docker Registry
registryctl        Registry 控制面
nginx              统一入口（80/443）
```

关键目录（均在 `data_volume` 下）：

```
data/
├── database/      PostgreSQL 数据
├── registry/      镜像 blob 与 manifest
├── secret/        core 密钥（secretkey）
├── ca_download/   证书下载
├── job_logs/      Job 日志
└── redis/         Redis 持久化
```

## 三、全新安装

### 1. 前置条件
- Docker 20.10+ 与 Docker Compose v2
- 80/443 端口空闲
- 磁盘 ≥ 50GB（镜像仓库增长较快）

### 2. 下载与配置
```bash
curl -LO https://github.com/goharbor/harbor/releases/download/v2.11.0/harbor-offline-installer-v2.11.0.tgz
tar xzvf harbor-offline-installer-v2.11.0.tgz
cd harbor
cp harbor.yml.tmpl harbor.yml
```

编辑 `harbor.yml`，至少修改：

```yaml
hostname: harbor.example.com        # 生产用域名；测试可用本机 IP
http:
  port: 80
# https:                            # 生产启用
#   port: 443
#   certificate: /path/fullchain.pem
#   private_key: /path/privkey.pem
harbor_admin_password: <强密码>
data_volume: /data/harbor
database:
  password: <数据库密码>
```

### 3. 初始化并启动
```bash
./prepare
docker compose up -d
```

### 4. 验证
```bash
curl -s http://<hostname>/api/v2.0/health
curl -s -o /dev/null -w '%{http_code}\n' http://<hostname>/v2/   # 401 表示 Registry 正常
docker login <hostname> -u admin
```

首次登录后修改管理员密码，并按需创建项目（如 `demo`）。

## 四、修改配置（hostname / 端口 / 证书）

`harbor.yml` 修改后**必须重新 prepare**，否则容器配置不会更新：

```bash
cd ~/harbor-install
cp harbor.yml harbor.yml.bak-$(date +%Y%m%d%H%M%S)
# 修改 hostname / port / https / data_volume
./prepare
docker compose up -d
```

注意：
- 改 `hostname` 后，**旧镜像地址（含旧 hostname 的 tag）不会自动迁移**，需要重新 push 或给镜像打新地址 tag；
- 数据目录 `data_volume` 不要随意改动；迁移时先停服务再整体拷贝；
- 只改密码不需要 `prepare`，重启 `harbor-core` 即可，但建议统一走 prepare。

## 五、日常运维命令

```bash
cd ~/harbor-install

docker compose ps                    # 组件状态
docker compose logs -f harbor-core   # 核心日志
docker compose restart harbor-core   # 重启单个组件
docker compose stop                  # 停止全部（数据保留）
docker compose up -d                 # 启动全部

curl -s http://192.168.0.111/api/v2.0/health   # 健康检查
```

## 六、平台接入

在平台「镜像仓库」中新增：

| 字段 | 值 |
| --- | --- |
| 类型 | Harbor |
| 地址 | `http://192.168.0.111`（生产为 `https://harbor.example.com`） |
| 用户名 / 密码 | Harbor 账号（建议专用机器人账号） |
| 项目 | `demo` |
| Insecure TLS | HTTP Harbor 勾选；HTTPS + 可信证书不勾 |
| 设为默认 | 是 |

接入后平台会用 `Harbor URL + 项目` 推导镜像地址，例如 `192.168.0.111/demo/hello-docker`。

验证：
- 「镜像仓库 → 测试连接」返回 `Docker Registry V2`；
- `GET /api/registries/{id}/image-repo?service=hello-docker` 返回正确前缀；
- 平台内构建（Kaniko）能推送成功，日志出现 `Pushed ...`。

## 七、让 Docker / K8s 信任 HTTP Harbor

### 本机 Docker（OrbStack）
`~/.orbstack/config/docker.json`：

```json
{
  "insecure-registries": ["192.168.0.111"],
  "registry-mirrors": ["https://docker.1ms.run"]
}
```

```bash
orb restart docker
docker info | grep -A3 "Insecure Registries"
docker login 192.168.0.111 -u admin
```

### Kubernetes 节点
生产推荐 HTTPS，不需要额外配置。若必须用 HTTP，在节点 containerd 配 hosts.toml：

```toml
# /etc/containerd/certs.d/192.168.0.111/hosts.toml
server = "http://192.168.0.111"

[host."http://192.168.0.111"]
  capabilities = ["pull", "resolve"]
```

并在 `/etc/containerd/config.toml` 中设置 `config_path = "/etc/containerd/certs.d"`，重启 containerd。

> OrbStack 自带的 K8s 使用 Docker 作为运行时，因此配置 Docker 的 `insecure-registries` 即可，无需单独改 containerd。

## 八、备份与恢复

### 备份
```bash
# 1) 数据库
docker exec harbor-db pg_dump -U postgres registry > harbor-db-$(date +%F).sql

# 2) 镜像与密钥（停服务后拷贝，保证一致性）
docker compose stop
tar czf harbor-data-$(date +%F).tar.gz -C ~/harbor data
docker compose up -d
```

### 恢复
1. 安装同版本 Harbor（或恢复原 `harbor.yml`）；
2. 停止服务；
3. 将备份的 `data/` 覆盖回 `data_volume`；
4. `docker compose up -d`；
5. 若只恢复了数据库，镜像 blob 缺失会导致 tag 不可拉取，需同时恢复 `data/registry`。

## 九、升级

```bash
# 1) 备份（见上）
# 2) 下载新版离线安装包，解压到新目录
# 3) 把旧 harbor.yml 拷到新目录（保留 hostname / data_volume / 密码）
cp ~/harbor-install/harbor.yml ~/harbor-new/harbor.yml
cd ~/harbor-new
./prepare
docker compose up -d
```

Harbor 只支持逐个大版本升级（如 2.9 → 2.10 → 2.11），跨多个版本需逐级升级。

## 十、常见问题

| 现象 | 原因 / 处理 |
| --- | --- |
| `/api/v2.0/health` 200 但 `192.168.x.x` 访问不了 | hostname 不是当前网卡 IP；改 `harbor.yml` 后需 `./prepare` + 重启；或本机 IP 变了 |
| 平台接入报 404 | 地址填成了 GitLab/Gitee 等其它系统，或 Harbor 地址不是根地址（应为 `http(s)://host`，不要带 `/api`） |
| `docker login` 报 `server gave HTTP response to HTTPS client` | Docker 未把该地址加入 `insecure-registries`（见第七节） |
| `docker push` 401 / denied | 账号无项目写权限；或未登录；检查项目是否存在 |
| 容器反复重启 / `harbor-core` unhealthy | 看 `docker compose logs harbor-core`；常见是数据库密码不一致、data 目录权限、磁盘满 |
| K8s Pod `ImagePullBackOff` | 节点不信任 Harbor（HTTP/证书）、镜像 tag 不存在、或镜像地址写错 |
| `no matching manifest for linux/arm64` | 镜像不是多架构；在对应架构上重新构建，或改用多架构基础镜像 |
| 磁盘占用持续增长 | Harbor 不会自动删除旧 tag；在 UI/API 执行垃圾回收（GC）并清理无用 artifact |

## 十一、生产建议

1. **HTTPS**：域名 + 可信证书，不要让节点配置 insecure registry；
2. **独立数据库/Redis**：生产不要用容器内 PostgreSQL，改用外部高可用实例；
3. **专用账号**：平台推送用机器人账号（仅项目写权限），集群拉取用只读账号；
4. **备份**：数据库 + registry 存储每日备份，异地保留；
5. **GC**：定期执行垃圾回收，设置 tag 保留策略；
6. **资源**：至少 4C8G，registry 存储使用独立磁盘；
7. **不要把 80 端口直接暴露公网**，前置反向代理/WAF 并限制来源。
