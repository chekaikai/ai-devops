# Prometheus / Grafana 本地栈部署与使用

本文记录本机 Docker 上的指标采集与可视化栈：Prometheus + Grafana。

> 本地开发/测试用：只监听 `127.0.0.1`，数据在 `deploy/local-stack/data`，不要直接用于生产。
>
> 说明：本地 GitLab 已移除（官方镜像仅 amd64，ARM 社区镜像启动不稳定）。需要代码仓库时建议用 Gitee/GitHub，或把 GitLab 部署到 x86 服务器。

## 一、组件与地址

| 组件 | 版本 | 地址 | 账号 |
| --- | --- | --- | --- |
| Prometheus | 2.53.2 | http://127.0.0.1:9091 | 无鉴权（仅本机） |
| Grafana | 11.1.4 | http://127.0.0.1:3000 | `admin` / `Grafana@12345` |
| node_exporter（macOS 宿主机） | 1.8.2 | http://127.0.0.1:9100/metrics | 无鉴权 |

目录：

```text
deploy/local-stack/
├── docker-compose.yml
├── prometheus/prometheus.yml
├── grafana/
│   ├── provisioning/datasources/prometheus.yml
│   ├── provisioning/dashboards/default.yml
│   └── dashboards/ops-overview.json
└── data/                      # Prometheus / Grafana 持久化数据
```

## 二、部署

```bash
cd devops-backend/deploy/local-stack
docker compose up -d prometheus grafana
```

验证：

```bash
docker compose ps
curl -fsS http://127.0.0.1:9091/-/healthy
curl -fsS http://127.0.0.1:3000/api/health
```

首次启动后 Grafana 已自动配置好 Prometheus 数据源和「运维平台 · 基础监控」仪表盘。

## 三、监控本机 macOS（node_exporter）

Prometheus 跑在 Docker 里，读不到 macOS 宿主机指标，所以要在 Mac 上单独跑一个 node_exporter。

### 1. 二进制与自启
- 二进制：`.tools/node_exporter-1.8.2.darwin-arm64/node_exporter`
- LaunchAgent：`~/Library/LaunchAgents/com.ops.node-exporter.plist`（已加载，开机自启）
- 监听：`0.0.0.0:9100`，Prometheus 通过 `host.docker.internal:9100` 抓取

验证：

```bash
curl -fsS http://127.0.0.1:9100/metrics | head
launchctl list | grep node-exporter
```

重载配置：

```bash
launchctl unload ~/Library/LaunchAgents/com.ops.node-exporter.plist
launchctl load -w ~/Library/LaunchAgents/com.ops.node-exporter.plist
```

### 2. Prometheus 抓取
`prometheus/prometheus.yml` 已包含：

```yaml
  - job_name: mac-host
    static_configs:
      - targets: ["host.docker.internal:9100"]
```

`http://127.0.0.1:9091/targets` 中 `mac-host` 应为 **UP**。修改配置后重启或热加载：

```bash
docker compose restart prometheus
# 或 curl -X POST http://127.0.0.1:9091/-/reload
```

### 3. Grafana 仪表盘
「Mac 主机监控」（uid `mac-overview`）已自动配置，包含：

- CPU 使用率 / 各模式 CPU
- 内存使用率（macOS 没有 `MemAvailable`，用 `active + internal + compressed` 估算）
- 1/5/15 分钟负载、运行时长
- 磁盘使用率（按挂载点）
- 网络收发速率

### 4. 再接入第二台 Mac

1）在第二台 Mac 上安装并启动 node_exporter（Apple Silicon 用 darwin-arm64 包）：

```bash
mkdir -p ~/ops-tools/textfile
cd ~/ops-tools
# 下载对应版本，或从第一台 Mac 拷贝整个 node_exporter 目录
curl -L -o node_exporter.tar.gz \
  https://github.com/prometheus/node_exporter/releases/download/v1.8.2/node_exporter-1.8.2.darwin-arm64.tar.gz
tar xzf node_exporter.tar.gz
printf '# TYPE mac_memory_total_bytes gauge\nmac_memory_total_bytes %s\n' "$(sysctl -n hw.memsize)" \
  > textfile/mac_memory.prom
```

用 LaunchAgent 自启（把路径换成第二台机器上的实际路径）：

```bash
cat > ~/Library/LaunchAgents/com.ops.node-exporter.plist <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>com.ops.node-exporter</string>
  <key>ProgramArguments</key><array>
    <string>/Users/你的用户名/ops-tools/node_exporter-1.8.2.darwin-arm64/node_exporter</string>
    <string>--web.listen-address=0.0.0.0:9100</string>
    <string>--collector.textfile.directory=/Users/你的用户名/ops-tools/textfile</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
</dict></plist>
EOF
launchctl load -w ~/Library/LaunchAgents/com.ops.node-exporter.plist
```

2）放行 9100 端口（macOS 防火墙开启时）：

```bash
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --add /Users/你的用户名/ops-tools/node_exporter-1.8.2.darwin-arm64/node_exporter
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --unblockapp /Users/你的用户名/ops-tools/node_exporter-1.8.2.darwin-arm64/node_exporter
```

3）在运行 Prometheus 的这台 Mac 上验证：

```bash
curl -fsS http://<第二台Mac的局域网IP>:9100/metrics | head
```

4）把目标加到 `prometheus/prometheus.yml`：

```yaml
  - job_name: mac-host
    static_configs:
      - targets: ["host.docker.internal:9100"]
        labels:
          host: mac-1
      - targets: ["192.168.0.102:9100"]
        labels:
          host: mac-2
```

```bash
docker compose restart prometheus
```

5）Grafana →「Mac 主机监控」→ 顶部 **主机** 下拉框，选 `mac-2` 即可；选 `All` 看全部。

> 如果 Prometheus 容器访问不到第二台 Mac 的局域网 IP，先在容器里验证：`docker exec ops-prometheus wget -qO- http://<IP>:9100/metrics`。OrbStack 默认可以访问局域网，不通时检查第二台 Mac 防火墙和路由器隔离。

### 5. macOS 指标说明
- `node_memory_MemTotal_bytes` 在 Darwin 上不存在，改用 textfile collector 写入 `.tools/textfile/mac_memory.prom` 提供总内存；
- `thermal` collector 在部分 Mac 上会报 `no CPU power status has been recorded`，不影响其他指标；
- 如需更完整的 macOS 指标，可再引入 `macmon` 等工具，但 CPU/内存/磁盘/网络已覆盖日常排障。

## 四、Prometheus 使用

### 1. 抓取目标
http://127.0.0.1:9091/targets

默认抓取：
- `prometheus`（自身）
- `grafana`（`/metrics`）
- `ops-platform`（`host.docker.internal:8081/metrics`，平台暂未暴露则为 DOWN，属正常）

### 2. 常用 PromQL
```promql
up                                   # 目标是否在线
sum(up)                              # 在线目标数
prometheus_tsdb_head_series          # 时间序列数量
rate(process_cpu_seconds_total[5m])  # 进程 CPU（cores）
process_resident_memory_bytes        # 常驻内存
scrape_duration_seconds              # 抓取耗时
```

### 3. 增加抓取目标
编辑 `prometheus/prometheus.yml`：

```yaml
  - job_name: my-service
    metrics_path: /metrics
    static_configs:
      - targets: ["host.docker.internal:8081"]
```

热加载：

```bash
curl -X POST http://127.0.0.1:9091/-/reload
```

数据默认保留 15 天，在 `data/prometheus`。

## 五、Grafana 使用

- 登录：http://127.0.0.1:3000 ，`admin` / `Grafana@12345`
- 数据源：已通过 provisioning 自动创建 Prometheus（`http://prometheus:9090`）
- 仪表盘：首页「运维平台 · 基础监控」，包含 UP 数、时间序列数、TSDB 占用、CPU/内存/抓取耗时、目标状态表

新增面板：仪表盘右上角 **Add → Visualization**，数据源选 Prometheus，输入 PromQL。

导入现成仪表盘：Dashboards → New → Import，填 Grafana 官网 dashboard ID（本机没有 node-exporter，Node Exporter 类面板会无数据）。

## 六、日常运维

```bash
cd devops-backend/deploy/local-stack
docker compose ps
docker compose logs -f prometheus
docker compose logs -f grafana
docker compose restart grafana
docker compose stop
docker compose up -d prometheus grafana
```

备份：

```bash
tar czf prometheus-data-$(date +%F).tar.gz -C deploy/local-stack/data prometheus
tar czf grafana-data-$(date +%F).tar.gz -C deploy/local-stack/data grafana
```

## 七、排障

| 现象 | 处理 |
| --- | --- |
| Grafana 数据源报错 | 确认 Prometheus 容器在运行；数据源地址是容器内 `http://prometheus:9090` |
| Prometheus target DOWN | 目标地址/端口不通；`ops-platform` DOWN 属预期 |
| 9090 端口被占用 | 本栈对外用 **9091**；容器内仍是 9090 |
| 端口冲突 | `lsof -nP -iTCP:<port> -sTCP:LISTEN` 查占用后改映射 |
| 想重置 Grafana 密码 | `docker compose exec grafana grafana cli admin reset-admin-password <新密码>` |

## 八、接入平台「自定义监控」

平台已经接好，打开 **监控大屏 → 自定义监控**（`/monitor-config`）可以看到：

### 1. Prometheus 数据源
- 名称：`本地 Prometheus`
- 地址：`http://127.0.0.1:9091`
- 认证：none
- 已设为默认，连接状态 `ok`

> 平台后端跑在宿主机，所以填 `127.0.0.1` 即可；如果后端部署到容器里，要改成容器能访问到的地址（如 `host.docker.internal:9091`）。

### 2. 已创建的 Mac 面板
| 面板 | PromQL | 类型 |
| --- | --- | --- |
| Mac CPU 使用率 | `100 - avg(rate(node_cpu_seconds_total{job="mac-host",host="mac-1",mode="idle"}[5m])) * 100` | stat |
| Mac 内存使用率 | `(active + internal + compressed) / mac_memory_total_bytes * 100` | stat |
| Mac 磁盘使用率 | `max((1 - avail / size) * 100)` | stat |
| Mac 1 分钟负载 | `node_load1{job="mac-host",host="mac-1"}` | line |
| Grafana · Mac 主机监控 | Grafana 仪表盘 URL | iframe |

### 3. 自定义面板
平台只接入 Prometheus 自定义面板，不再嵌入 Grafana 面板：

- 数据源：`本地 Prometheus`（`http://127.0.0.1:9091`）；
- 面板在 `/monitor-config` 里维护：PromQL、单位、图表类型、阈值；
- 大屏 `/monitor` 只渲染这些自定义面板。

Grafana 仍可单独打开 `http://127.0.0.1:3000` 使用，只是不嵌入平台。

### 4. 多主机选择
监控大屏右上角有 **主机** 下拉框：
- `全部主机`：PromQL 里 `$host` 替换为 `.*`；
- 选具体主机（如 `mac-1`）：替换为 `mac-1`。

面板 PromQL 用 `host=~"$host"` 即可自动跟随；新增主机后，下拉框会从 Prometheus 的 `host` 标签自动发现。

### 5. 新增/修改面板
1. 打开 `/monitor-config`；
2. 「新增面板」选择数据源、填 PromQL（或选 `Grafana 嵌入面板` 填仪表盘 URL）；
3. 保存后回到 `/monitor` 即可看到，监控大屏每 15 秒自动刷新。

> 注意：百分比类面板不要直接对多个挂载点求和，否则会出现 400%+ 的数值；用 `max()` / `avg()` 聚合。

## 九、安全建议

1. 生产改域名 + HTTPS，前置反向代理与鉴权；
2. 修改 Grafana admin 默认密码；
3. Prometheus/Grafana 不直接暴露公网；
4. 定期备份 `data/prometheus`、`data/grafana`。
