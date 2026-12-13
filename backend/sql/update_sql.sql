-- 升级 SQL：适用于已执行 init.sql（0001 基线）的库，一次性执行全部增量变更。
--
-- 用法：
--   mysql -u root -p ops_platform < sql/update_sql.sql
--
-- 注意：
--   - 全新部署不要执行本文件，直接执行 sql/init.sql（已包含以下全部内容）；
--   - 升级前建议先备份（mysqldump --single-transaction）；
--   - 本文件可重复执行吗？部分语句（DROP/UPDATE/ALTER）非幂等，
--     已升级过的库请不要重复执行，执行前用 schema_migrations 或 SHOW TABLES 确认版本。
--
-- 本文件由历史迁移文件合并生成（版本号 0002 起，内容同 sql/init.sql 的后半段）。
-- 版本号与顺序：0002 → 0004 → ... → 0014。

-- ===== 0002_docker_hosts.sql =====
-- Docker 环境：一台可通过 SSH 访问、已安装 Docker 的机器。
-- 密码沿用 hosts 的约定：由 cryptox 加密后写入，列里可能同时存在历史明文。
CREATE TABLE docker_hosts (
  id              VARCHAR(64)  NOT NULL,
  name            VARCHAR(191) NOT NULL,
  ip              VARCHAR(64)  NOT NULL,
  ssh_port        INT          NOT NULL DEFAULT 22,
  ssh_user        VARCHAR(191) NOT NULL DEFAULT '',
  ssh_password    TEXT         NOT NULL DEFAULT (''),
  docker_version  VARCHAR(64)  NOT NULL DEFAULT '',
  description     VARCHAR(500) NOT NULL DEFAULT '',
  status          VARCHAR(32)  NOT NULL DEFAULT 'unknown',
  last_checked_at VARCHAR(40)  NOT NULL DEFAULT '',
  last_error      TEXT         NOT NULL DEFAULT (''),
  created_at      VARCHAR(40)  NOT NULL,
  updated_at      VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_docker_hosts_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- ===== 0004_k8s_cluster_description.sql =====
-- 集群描述：K8s 集群列表需要区分用途（生产 / 测试 / 边缘），
-- 只有名称和 API Server 时运维只能靠记忆判断。
-- 注意：MySQL 不支持 ADD COLUMN IF NOT EXISTS，靠 schema_migrations 保证只执行一次。
ALTER TABLE k8s_clusters
  ADD COLUMN description VARCHAR(500) NOT NULL DEFAULT '' AFTER name;

-- ===== 0005_drop_vm_environments.sql =====
-- 虚拟机环境模块已下线：删除平台与台账两张表。
-- 若后续重新启用该模块，请新建迁移重新建表，不要修改历史迁移文件。
DROP TABLE IF EXISTS vm_instances;
DROP TABLE IF EXISTS vm_platforms;

-- ===== 0006_delete_unused_settings.sql =====
-- 清理已经失效的全局设置项。
--
-- 这些键此前只在设置页展示，运行时读取的仍是环境变量，改动不会生效：
--   adapter_mode / metrics_backend / config_deploy_backend / platform_build
--   platform_name / platform_logo / default_env
--   access_token_ttl / refresh_token_ttl_days / allow_registration / cors_origins
-- 对应代码已删除，这里同步清掉历史数据，避免以后误以为它们还在生效。
DELETE FROM settings WHERE setting_key IN (
  'adapter_mode',
  'metrics_backend',
  'config_deploy_backend',
  'platform_build',
  'platform_name',
  'platform_logo',
  'default_env',
  'access_token_ttl',
  'refresh_token_ttl_days',
  'allow_registration',
  'cors_origins'
);

-- ===== 0007_integrations_gitee_kind.sql =====
-- 集成类型新增 gitee（码云）。
-- 0001 基线里的 CHECK 只允许 jenkins / gitlab，这里替换约束。
-- MySQL 8.0.16+ 支持 DROP CHECK；约束名沿用基线定义的名字。
ALTER TABLE integrations DROP CHECK chk_integrations_kind;

ALTER TABLE integrations
  ADD CONSTRAINT chk_integrations_kind CHECK (kind IN ('jenkins','gitlab','gitee'));

-- ===== 0008_clean_gitlab_project.sql =====
-- 绑定里粘贴过带 .git 的克隆路径（如 owner/repo.git），API 拼出来会 404。
-- 这里把历史数据统一成 owner/repo；带完整 URL 的由后端调用时归一化。
UPDATE services
SET gitlab_project = TRIM(TRAILING '.git' FROM gitlab_project)
WHERE gitlab_project LIKE '%.git';

-- ===== 0009_remove_language_setting.sql =====
-- 界面语言已移到右上角账户菜单，不再通过「系统设置」维护。
DELETE FROM settings WHERE setting_key = 'language';

-- ===== 0010_rename_build_step.sql =====
-- 发布步骤名去掉具体 CI 产品名，统一叫「构建镜像」。
UPDATE release_steps SET name = '构建镜像' WHERE name = 'Jenkins 构建';

-- ===== 0011_monitor_datasource_kind.sql =====
-- 数据源类型：prometheus（PromQL）或 grafana（仪表盘嵌入）。
ALTER TABLE prom_datasources
  ADD COLUMN kind VARCHAR(32) NOT NULL DEFAULT 'prometheus' AFTER name;

-- ===== 0012_env_prd_dev_qas.sql =====
-- 环境统一为 prd / dev / qas。
UPDATE hosts SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

UPDATE service_targets SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

UPDATE releases SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

UPDATE configs SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

UPDATE config_deployments SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

-- ===== 0013_audit_log_indexes.sql =====
-- 审计列表支持按操作人 / 操作类型 / 目标对象过滤，并统一按时间倒序取当页。
-- 之前只有 created_at 单列索引：带过滤条件时优化器只能全表扫描再 filesort，
-- 审计表随运行时间增长会明显拖慢列表与 COUNT(*)。
CREATE INDEX idx_audit_actor ON audit_logs (actor_id, created_at DESC);
CREATE INDEX idx_audit_action ON audit_logs (action, created_at DESC);
CREATE INDEX idx_audit_target ON audit_logs (target_id, created_at DESC);

-- ===== 0014_aiops_runs.sql =====
-- 巡检历史留档：每轮巡检保存汇总指标与当轮发现项快照（JSON），
-- 使历史巡检报告可追溯、可下载，而不是只能看到最近一轮。
CREATE TABLE IF NOT EXISTS aiops_runs (
  id             VARCHAR(64)  NOT NULL,
  run_at         VARCHAR(40)  NOT NULL,
  engine         VARCHAR(64)  NOT NULL DEFAULT '',
  categories     MEDIUMTEXT   NOT NULL DEFAULT (''),
  scanned        INT          NOT NULL DEFAULT 0,
  new_count      INT          NOT NULL DEFAULT 0,
  resolved_count INT          NOT NULL DEFAULT 0,
  duration_ms    BIGINT       NOT NULL DEFAULT 0,
  warnings       MEDIUMTEXT   NOT NULL DEFAULT (''),
  findings       MEDIUMTEXT   NOT NULL DEFAULT (''),
  llm_enabled    TINYINT(1)   NOT NULL DEFAULT 0,
  llm_model      VARCHAR(191) NOT NULL DEFAULT '',
  PRIMARY KEY (id),
  KEY idx_aiops_runs_time (run_at DESC)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
-- 2026-12-13: 镜像仓库支持「镜像地址」与「管理地址」分离
-- 平台连 Harbor 用 url（如 192.168.0.102），而集群拉取/CI 推送可能要用另一个可达地址（如 127.0.0.1:80）。
ALTER TABLE image_registries ADD COLUMN image_host VARCHAR(255) NOT NULL DEFAULT '' AFTER url;

-- ===== 0015_remove_demo_registry.sql =====
-- 平台只对接真实镜像仓库，移除自带的演示仓库与 demo 标记列。
DELETE FROM image_registries WHERE demo = 1;
ALTER TABLE image_registries DROP COLUMN demo;


-- ===== 0016_release_language.sql =====
-- 语言改为「每次发布时选择」：同一个服务在不同发布里可以用不同语言的通用流水线。
-- 发布单记下当时选的语言，执行时按它取模板（空串 = 历史单，按服务 runtime 解释）。
ALTER TABLE releases ADD COLUMN language VARCHAR(32) NOT NULL DEFAULT '' AFTER pipeline;
