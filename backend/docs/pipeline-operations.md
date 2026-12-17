# 流水线配置和验收

## 独立 Runner

对专用构建命名空间应用 `deploy/k8s/runner-rbac.example.yaml`，不要在其中存放业务凭据。
`PIPELINE_RUNNER_CLUSTER_ID` 指向平台登记的集群，`PIPELINE_RUNNER_NAMESPACE` 设置为 pipeline-builds。
平台连接身份需要有权为该命名空间的 pipeline-job-manager 创建短期 TokenRequest。
已有独立 kubeconfig 的环境可继续使用 PIPELINE_RUNNER_KUBECONFIG，两种方式互斥。
任务容器不挂载管理令牌，使用 UID/GID 1000。镜像需允许非 root 运行。
只有配置了对应 PIPELINE_RUNNER_IMAGE_* 的插件才会出现在步骤列表中。

使用 serviceId 和 branch 拉取代码，command 留空启用预设。自定义镜像可在 JSON 中指定 command 和 args。
请只使用可信代码库，显式授权后才将凭据提供给任务。env 中的密钥使用对象引用，例如
`{"env":{"SONAR_TOKEN":{"$var":"SONAR_TOKEN"}}}`。不要把密码直接写进定义或命令参数。
SonarQube 使用 serverUrl、projectKey 并等待质量门禁。Helm 默认 lint，template 和 upgrade 需要 release 和 namespace，
upgrade 还需 env.KUBE_CONFIG 引用仅有目标权限的 kubeconfig，启用 atomic 和 wait。
BuildKit 使用受信内网的远程 buildkitd，address 为 tcp:// 服务地址，destination 为推送目标，
私有仓库可用 env 中的 config.json 引用 Docker 认证配置。不要将无认证的 buildkitd 暴露到公网。

## 发布

healthUrl 为从平台可达的 HTTP(S) 地址，不支持凭据、查询参数或重定向。需连续三次 2xx。
滚动发布和金丝雀发布可启用 autoRollback。首次创建没有上一版本，不能自动回滚。
金丝雀使用预先建立的独立候选 Deployment。副本数不表示流量权重，流量分配由 Service 或网关决定。
追加审批批次会生成依赖于上一批的审批步骤。审批时复核指标，拒绝后如需撤回已发布的批次，从执行详情发起回滚。
手动回滚针对单个成功步骤，恢复前一镜像引用和副本数。旧记录缺少修订证据时不会显示回滚按钮。
生产请固定镜像摘要。可变 tag 无法保证还原历史字节。蓝绿的 Service 切换失败会尝试恢复原 selector。

## 触发和凭据

管理员可在流水线详情配置 GitLab 项目 ID、分支或标签和启用状态。首次保存、变更项目、轮换时显示一次 token。
将 URL 和 token 填入 GitLab Webhook。要求带 Idempotency-Key 或 X-Gitlab-Event-UUID。
保留原有环境变量方式的全局接收端点。数据库升级使用 backend/sql/update_sql.sql 中的 pipeline_gitlab_hooks 建表语句。
SSH 旧密钥迁移仅针对主机表。临时注入 PREVIOUS_CREDENTIAL_KEY 并重建 app，确认迁移后移除旧密钥并重建。
缺少旧密钥时通过主机编辑安全地重新录入 SSH 密码。不要修改整个系统的当前密钥。

## 应用交付与并发发布

快速发布沿用 /releases 和原有的多级审批、发布单与日志。审批结束后，平台根据发布步骤生成串行 DAG，
用流水线引擎执行制品校验、构建或复用、下发、滚动等待和验证。标准步骤仅在该任务内注册。
自定义流水线仍支持分支和步骤审批。两个入口共同执行禁止本人审批的规则，管理员例外。
历史流水线缺少发起人 ID 时按原显示名比对，新增执行使用提交时的用户 ID。

发布记录按创建时间合并发布单与包含部署插件的流水线执行。每次执行只计一行，流水线版本为定义版本。
纯构建和测试仍在流水线详情中查看。回滚从对应详情发起，快速发布复用历史制品，流水线恢复步骤快照。

同一 MySQL 实例上的平台副本共用发布锁。K8s 按登记集群名称、命名空间、资源类型及名称互斥，
蓝绿切换同时锁定 Service，SSH 与 Docker 按主机 IP 互斥。获取失败直接报告冲突，可在另一任务结束后重试。
快速发布预演不占锁。锁只覆盖部署插件执行期间，审批间隔、外部脚本、Helm 及手工 kubectl 操作不在互斥范围内。
每个持锁任务占用一个数据库连接，连接中断会释放锁。多副本升级时先排空旧版本执行中的发布。
