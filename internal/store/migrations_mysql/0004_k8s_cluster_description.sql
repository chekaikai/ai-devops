-- 集群描述：K8s 集群列表需要区分用途（生产 / 测试 / 边缘），
-- 只有名称和 API Server 时运维只能靠记忆判断。
-- 注意：MySQL 不支持 ADD COLUMN IF NOT EXISTS，靠 schema_migrations 保证只执行一次。
ALTER TABLE k8s_clusters
  ADD COLUMN description VARCHAR(500) NOT NULL DEFAULT '' AFTER name;
