-- 初始化 SQL：全新部署时一次性执行（应用启动时无需再迁移）。
--
-- 用法：
--   mysql -u root -p ops_platform < sql/init.sql
--
-- 作用：
--   1. 创建 schema_migrations 版本表；
--   2. 按版本顺序执行全部迁移（0001_init ~ 0013_audit_log_indexes），建出完整 schema；
--   3. 把所有版本标记为已应用，应用启动时不会再重复建表。
--
-- 升级时执行 sql/update_sql.sql（基线之后的全部增量变更）；
-- 不要在已初始化的库上重复执行本文件（表已存在会报错）。
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INT          NOT NULL,
    name       VARCHAR(191) NOT NULL,
    applied_at VARCHAR(40)  NOT NULL,
    PRIMARY KEY (version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- ===== 0001_init.sql =====
-- MySQL 8.0.19+ 基线结构。
--
-- 这里把 SQLite 时代的 v1–v14 折叠成一份最终结构：
--   1. 新环境直接建出「当前版本」的表，不再重放十几条 ALTER；
--   2. 旧库迁移用 cmd/migrate-sqlite-to-mysql 逐表搬运数据。
--
-- 类型约定：
--   - 时间仍是 ISO-8601 字符串（VARCHAR(40)），由 internal/clock 统一生成，
--     应用里所有时间比较/排序都按字符串进行，迁移时不需要转换时区；
--   - 布尔用 TINYINT(1)，database/sql 可直接扫描进 bool；
--   - 主键、唯一键、索引列一律用 VARCHAR，避免 MySQL 对 TEXT 索引的限制；
--   - 长文本（配置正文、Jenkinsfile、事件 payload）用 MEDIUMTEXT。

CREATE TABLE users (
  id            VARCHAR(64)  NOT NULL,
  email         VARCHAR(255) NOT NULL,
  name          VARCHAR(255) NOT NULL,
  password_hash VARCHAR(255) NOT NULL,
  role          VARCHAR(32)  NOT NULL,
  created_at    VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_users_email (email),
  CONSTRAINT chk_users_role CHECK (role IN ('admin','operator','approver','viewer'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE refresh_tokens (
  id          VARCHAR(64)  NOT NULL,
  user_id     VARCHAR(64)  NOT NULL,
  token_hash  VARCHAR(128) NOT NULL,
  expires_at  VARCHAR(40)  NOT NULL,
  revoked_at  VARCHAR(40)  NULL,
  replaced_by VARCHAR(64)  NULL,
  created_at  VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_refresh_tokens_hash (token_hash),
  KEY idx_refresh_tokens_user (user_id),
  CONSTRAINT fk_refresh_tokens_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE hosts (
  id                VARCHAR(64)  NOT NULL,
  name              VARCHAR(191) NOT NULL,
  ip                VARCHAR(64)  NOT NULL,
  env               VARCHAR(64)  NOT NULL,
  group_name        VARCHAR(191) NOT NULL,
  os                VARCHAR(191) NOT NULL DEFAULT 'CentOS 7.9',
  cpu_cores         INT          NOT NULL DEFAULT 4,
  mem_mb            INT          NOT NULL DEFAULT 8192,
  status            VARCHAR(32)  NOT NULL DEFAULT 'online',
  agent_version     VARCHAR(191) NOT NULL DEFAULT 'node_exporter 1.7.0',
  last_seen         VARCHAR(40)  NULL,
  created_at        VARCHAR(40)  NOT NULL,
  ssh_user          VARCHAR(191) NOT NULL DEFAULT '',
  ssh_password      TEXT         NOT NULL DEFAULT (''),
  ssh_port          INT          NOT NULL DEFAULT 0,
  last_probe_at     VARCHAR(40)  NOT NULL DEFAULT '',
  last_probe_status VARCHAR(32)  NOT NULL DEFAULT '',
  last_probe_error  TEXT         NOT NULL DEFAULT (''),
  PRIMARY KEY (id),
  UNIQUE KEY uk_hosts_name (name),
  KEY idx_hosts_env (env)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE services (
  id                     VARCHAR(64)  NOT NULL,
  service_key            VARCHAR(128) NOT NULL,
  name                   VARCHAR(255) NOT NULL,
  owner                  VARCHAR(255) NOT NULL,
  repo_url               VARCHAR(512) NOT NULL DEFAULT '',
  jenkins_job            VARCHAR(255) NOT NULL,
  runtime                VARCHAR(32)  NOT NULL DEFAULT 'java',
  deploy_mode            VARCHAR(32)  NOT NULL DEFAULT 'ansible',
  health_check_url       VARCHAR(512) NOT NULL DEFAULT '',
  created_at             VARCHAR(40)  NOT NULL,
  jenkins_integration_id VARCHAR(64)  NOT NULL DEFAULT '',
  gitlab_integration_id  VARCHAR(64)  NOT NULL DEFAULT '',
  gitlab_project         VARCHAR(255) NOT NULL DEFAULT '',
  default_branch         VARCHAR(191) NOT NULL DEFAULT 'master',
  artifact_type          VARCHAR(32)  NOT NULL DEFAULT 'image',
  dockerfile_path        VARCHAR(512) NOT NULL DEFAULT '',
  build_args             TEXT         NOT NULL DEFAULT (''),
  git_credential         TEXT         NOT NULL DEFAULT (''),
  PRIMARY KEY (id),
  UNIQUE KEY uk_services_key (service_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE service_targets (
  id            VARCHAR(64)  NOT NULL,
  service_id    VARCHAR(64)  NOT NULL,
  env           VARCHAR(64)  NOT NULL,
  ansible_group VARCHAR(191) NOT NULL,
  port          INT          NOT NULL DEFAULT 8080,
  replicas      INT          NOT NULL DEFAULT 1,
  created_at    VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_service_targets_env (service_id, env),
  CONSTRAINT fk_service_targets_service FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE releases (
  id                  VARCHAR(64)  NOT NULL,
  service_id          VARCHAR(64)  NOT NULL,
  env                 VARCHAR(64)  NOT NULL,
  version             VARCHAR(128) NOT NULL,
  branch              VARCHAR(191) NOT NULL DEFAULT 'master',
  commit_sha          VARCHAR(64)  NOT NULL DEFAULT '',
  status              VARCHAR(32)  NOT NULL,
  requested_by        VARCHAR(64)  NOT NULL,
  requested_by_name   VARCHAR(255) NOT NULL,
  approved_by         VARCHAR(64)  NULL,
  approved_by_name    VARCHAR(255) NULL,
  approved_at         VARCHAR(40)  NULL,
  reject_reason       TEXT         NULL,
  jenkins_build_no    INT          NULL,
  failure_reason      TEXT         NULL,
  started_at          VARCHAR(40)  NULL,
  finished_at         VARCHAR(40)  NULL,
  created_at          VARCHAR(40)  NOT NULL,
  updated_at          VARCHAR(40)  NOT NULL,
  target_type         VARCHAR(32)  NOT NULL DEFAULT 'vm',
  target_json         TEXT         NOT NULL DEFAULT ('{}'),
  dry_run             TINYINT(1)   NOT NULL DEFAULT 1,
  skip_build          TINYINT(1)   NOT NULL DEFAULT 0,
  registry_id         VARCHAR(64)  NOT NULL DEFAULT '',
  redeploy_from       VARCHAR(64)  NOT NULL DEFAULT '',
  image               VARCHAR(512) NOT NULL DEFAULT '',
  pipeline            MEDIUMTEXT   NOT NULL DEFAULT (''),
  -- 本次发布选定的语言（java/node/python/go/other）：决定用哪套通用流水线模板。
  -- 空串是历史数据，执行时按服务目录的 runtime 解释。
  language            VARCHAR(32)  NOT NULL DEFAULT '',
  approval_chain      TEXT         NOT NULL DEFAULT (''),
  gray_weights        TEXT         NOT NULL DEFAULT (''),
  rollback_from       VARCHAR(64)  NOT NULL DEFAULT '',
  rollback_to_version VARCHAR(128) NOT NULL DEFAULT '',
  PRIMARY KEY (id),
  KEY idx_releases_service (service_id, env),
  KEY idx_releases_status (status),
  KEY idx_releases_target_type (target_type),
  KEY idx_releases_redeploy_from (redeploy_from),
  CONSTRAINT fk_releases_service FOREIGN KEY (service_id) REFERENCES services(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE release_steps (
  id          VARCHAR(64)  NOT NULL,
  release_id  VARCHAR(64)  NOT NULL,
  seq         INT          NOT NULL,
  name        VARCHAR(255) NOT NULL,
  status      VARCHAR(32)  NOT NULL DEFAULT 'pending',
  detail      MEDIUMTEXT   NOT NULL DEFAULT (''),
  started_at  VARCHAR(40)  NULL,
  finished_at VARCHAR(40)  NULL,
  PRIMARY KEY (id),
  KEY idx_release_steps_release (release_id, seq),
  CONSTRAINT fk_release_steps_release FOREIGN KEY (release_id) REFERENCES releases(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE approvals (
  id                VARCHAR(64)  NOT NULL,
  release_id        VARCHAR(64)  NOT NULL,
  status            VARCHAR(32)  NOT NULL,
  requested_by      VARCHAR(64)  NOT NULL,
  requested_by_name VARCHAR(255) NOT NULL,
  decided_by        VARCHAR(64)  NULL,
  decided_by_name   VARCHAR(255) NULL,
  comment           TEXT         NOT NULL DEFAULT (''),
  decided_at        VARCHAR(40)  NULL,
  created_at        VARCHAR(40)  NOT NULL,
  seq               INT          NOT NULL DEFAULT 1,
  total             INT          NOT NULL DEFAULT 1,
  level_name        VARCHAR(255) NOT NULL DEFAULT '',
  PRIMARY KEY (id),
  KEY idx_approvals_status (status),
  CONSTRAINT fk_approvals_release FOREIGN KEY (release_id) REFERENCES releases(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE configs (
  id         VARCHAR(64)  NOT NULL,
  service_id VARCHAR(64)  NOT NULL,
  env        VARCHAR(64)  NOT NULL,
  name       VARCHAR(255) NOT NULL,
  format     VARCHAR(32)  NOT NULL DEFAULT 'yaml',
  content    MEDIUMTEXT   NOT NULL DEFAULT (''),
  version    INT          NOT NULL DEFAULT 1,
  updated_by VARCHAR(64)  NOT NULL,
  updated_at VARCHAR(40)  NOT NULL,
  created_at VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_configs_scope (service_id, env, name),
  CONSTRAINT fk_configs_service FOREIGN KEY (service_id) REFERENCES services(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE config_deployments (
  id              VARCHAR(64)  NOT NULL,
  config_id       VARCHAR(64)  NOT NULL,
  service_id      VARCHAR(64)  NOT NULL,
  env             VARCHAR(64)  NOT NULL,
  status          VARCHAR(32)  NOT NULL,
  target_group    VARCHAR(191) NOT NULL,
  operator_id     VARCHAR(64)  NOT NULL,
  operator_name   VARCHAR(255) NOT NULL,
  ansible_task_id VARCHAR(128) NULL,
  output          MEDIUMTEXT   NOT NULL DEFAULT (''),
  created_at      VARCHAR(40)  NOT NULL,
  finished_at     VARCHAR(40)  NULL,
  PRIMARY KEY (id),
  KEY idx_config_deployments_config (config_id),
  CONSTRAINT fk_config_deployments_config FOREIGN KEY (config_id) REFERENCES configs(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE audit_logs (
  id          VARCHAR(64)  NOT NULL,
  actor_id    VARCHAR(64)  NOT NULL,
  actor_name  VARCHAR(255) NOT NULL,
  action      VARCHAR(128) NOT NULL,
  target_type VARCHAR(64)  NOT NULL,
  target_id   VARCHAR(64)  NOT NULL,
  detail      MEDIUMTEXT   NOT NULL DEFAULT (''),
  ip          VARCHAR(64)  NOT NULL DEFAULT '',
  created_at  VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  KEY idx_audit_created (created_at DESC)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE jobs (
  id               VARCHAR(64) NOT NULL,
  kind             VARCHAR(64) NOT NULL,
  ref_id           VARCHAR(64) NOT NULL,
  status           VARCHAR(32) NOT NULL,
  attempts         INT         NOT NULL DEFAULT 0,
  cancel_requested TINYINT(1)  NOT NULL DEFAULT 0,
  error            TEXT        NOT NULL DEFAULT (''),
  created_at       VARCHAR(40) NOT NULL,
  updated_at       VARCHAR(40) NOT NULL,
  PRIMARY KEY (id),
  KEY idx_jobs_status (status, created_at),
  KEY idx_jobs_ref (kind, ref_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- seq 保留为自增主键：它同时是 SSE 的 Last-Event-ID，
-- 迁移旧库时由迁移工具显式写入原值，保证断线回放的时间线不断裂。
CREATE TABLE release_events (
  seq        BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  release_id VARCHAR(64)     NOT NULL,
  payload    MEDIUMTEXT      NOT NULL,
  created_at VARCHAR(40)     NOT NULL,
  PRIMARY KEY (seq),
  KEY idx_release_events_release (release_id, seq)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE integrations (
  id              VARCHAR(64)  NOT NULL,
  kind            VARCHAR(32)  NOT NULL,
  name            VARCHAR(255) NOT NULL,
  base_url        VARCHAR(512) NOT NULL,
  username        VARCHAR(255) NOT NULL DEFAULT '',
  secret          TEXT         NOT NULL DEFAULT (''),
  verify_ssl      TINYINT(1)   NOT NULL DEFAULT 1,
  enabled         TINYINT(1)   NOT NULL DEFAULT 1,
  last_status     VARCHAR(32)  NOT NULL DEFAULT 'unknown',
  last_checked_at VARCHAR(40)  NULL,
  last_error      TEXT         NOT NULL DEFAULT (''),
  created_at      VARCHAR(40)  NOT NULL,
  updated_at      VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_integrations_kind_name (kind, name),
  CONSTRAINT chk_integrations_kind CHECK (kind IN ('jenkins','gitlab'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE k8s_clusters (
  id                VARCHAR(64)  NOT NULL,
  name              VARCHAR(191) NOT NULL,
  api_server        VARCHAR(512) NOT NULL,
  auth_type         VARCHAR(32)  NOT NULL DEFAULT 'token',
  token             TEXT         NOT NULL DEFAULT (''),
  kubeconfig        MEDIUMTEXT   NOT NULL DEFAULT (''),
  ca_cert           MEDIUMTEXT   NOT NULL DEFAULT (''),
  skip_tls_verify   TINYINT(1)   NOT NULL DEFAULT 0,
  default_namespace VARCHAR(191) NOT NULL DEFAULT 'default',
  enabled           TINYINT(1)   NOT NULL DEFAULT 1,
  last_status       VARCHAR(32)  NOT NULL DEFAULT 'unknown',
  last_checked_at   VARCHAR(40)  NULL,
  last_error        TEXT         NOT NULL DEFAULT (''),
  created_at        VARCHAR(40)  NOT NULL,
  updated_at        VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_k8s_clusters_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE prom_datasources (
  id              VARCHAR(64)  NOT NULL,
  name            VARCHAR(191) NOT NULL,
  base_url        VARCHAR(512) NOT NULL,
  auth_type       VARCHAR(32)  NOT NULL DEFAULT 'none',
  username        VARCHAR(255) NOT NULL DEFAULT '',
  secret          TEXT         NOT NULL DEFAULT (''),
  is_default      TINYINT(1)   NOT NULL DEFAULT 0,
  enabled         TINYINT(1)   NOT NULL DEFAULT 1,
  last_status     VARCHAR(32)  NOT NULL DEFAULT 'unknown',
  last_checked_at VARCHAR(40)  NULL,
  last_error      TEXT         NOT NULL DEFAULT (''),
  created_at      VARCHAR(40)  NOT NULL,
  updated_at      VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_prom_datasources_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE monitor_panels (
  id            VARCHAR(64)  NOT NULL,
  datasource_id VARCHAR(64)  NOT NULL,
  title         VARCHAR(255) NOT NULL,
  query         TEXT         NOT NULL,
  unit          VARCHAR(64)  NOT NULL DEFAULT '',
  kind          VARCHAR(32)  NOT NULL DEFAULT 'line',
  span          INT          NOT NULL DEFAULT 1,
  sort          INT          NOT NULL DEFAULT 0,
  warn          DOUBLE       NOT NULL DEFAULT 0,
  crit          DOUBLE       NOT NULL DEFAULT 0,
  created_at    VARCHAR(40)  NOT NULL,
  updated_at    VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  KEY idx_monitor_panels_ds (datasource_id, sort),
  CONSTRAINT fk_monitor_panels_ds FOREIGN KEY (datasource_id) REFERENCES prom_datasources(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE aiops_findings (
  id          VARCHAR(64)  NOT NULL,
  fingerprint VARCHAR(191) NOT NULL,
  title       VARCHAR(512) NOT NULL,
  severity    VARCHAR(32)  NOT NULL,
  category    VARCHAR(64)  NOT NULL,
  target      VARCHAR(255) NOT NULL,
  metric      VARCHAR(128) NOT NULL DEFAULT '',
  value       DOUBLE       NOT NULL DEFAULT 0,
  threshold   DOUBLE       NOT NULL DEFAULT 0,
  evidence    MEDIUMTEXT   NOT NULL DEFAULT (''),
  analysis    MEDIUMTEXT   NOT NULL DEFAULT (''),
  suggestion  MEDIUMTEXT   NOT NULL DEFAULT (''),
  status      VARCHAR(32)  NOT NULL DEFAULT 'open',
  detected_at VARCHAR(40)  NOT NULL,
  updated_at  VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_aiops_fingerprint (fingerprint),
  KEY idx_aiops_status (status, detected_at DESC)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 每轮巡检的留档：汇总指标 + 当轮发现项快照（JSON），历史报告据此下载。
CREATE TABLE aiops_runs (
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

CREATE TABLE image_registries (
  id              VARCHAR(64)  NOT NULL,
  name            VARCHAR(191) NOT NULL,
  kind            VARCHAR(32)  NOT NULL DEFAULT 'docker',
  url             VARCHAR(512) NOT NULL,
  image_host      VARCHAR(255) NOT NULL DEFAULT '',
  username        VARCHAR(255) NOT NULL DEFAULT '',
  password        TEXT         NOT NULL DEFAULT (''),
  project         VARCHAR(255) NOT NULL DEFAULT '',
  insecure_tls    TINYINT(1)   NOT NULL DEFAULT 0,
  is_default      TINYINT(1)   NOT NULL DEFAULT 0,
  enabled         TINYINT(1)   NOT NULL DEFAULT 1,
  last_status     VARCHAR(32)  NOT NULL DEFAULT 'unknown',
  last_checked_at VARCHAR(40)  NULL,
  last_error      TEXT         NOT NULL DEFAULT (''),
  created_at      VARCHAR(40)  NOT NULL,
  updated_at      VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_image_registries_name (name),
  KEY idx_image_registries_default (is_default)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE aiops_models (
  id         VARCHAR(64)  NOT NULL,
  name       VARCHAR(255) NOT NULL,
  base_url   VARCHAR(512) NOT NULL,
  api_key    TEXT         NOT NULL DEFAULT (''),
  model      VARCHAR(191) NOT NULL,
  timeout_ms INT          NOT NULL DEFAULT 20000,
  is_default TINYINT(1)   NOT NULL DEFAULT 0,
  enabled    TINYINT(1)   NOT NULL DEFAULT 1,
  created_at VARCHAR(40)  NOT NULL,
  updated_at VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE aiops_mcp_agents (
  id          VARCHAR(64)  NOT NULL,
  name        VARCHAR(255) NOT NULL,
  transport   VARCHAR(32)  NOT NULL DEFAULT 'sse',
  url         VARCHAR(512) NOT NULL,
  token       TEXT         NOT NULL DEFAULT (''),
  description TEXT         NOT NULL DEFAULT (''),
  enabled     TINYINT(1)   NOT NULL DEFAULT 1,
  created_at  VARCHAR(40)  NOT NULL,
  updated_at  VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- key 是 MySQL 保留字，统一改成 setting_key；对外 JSON 仍叫 key，接口不变。
CREATE TABLE settings (
  setting_key VARCHAR(191) NOT NULL,
  value       TEXT         NOT NULL DEFAULT (''),
  updated_at  VARCHAR(40)  NOT NULL,
  PRIMARY KEY (setting_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 镜像仓库由管理员在「镜像仓库」模块中登记，不再内置任何示例仓库。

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
INSERT INTO schema_migrations (version, name, applied_at) VALUES
(1, 'init', '2026-12-11T00:00:00Z'),
(2, 'docker_hosts', '2026-12-11T00:00:00Z'),
(4, 'k8s_cluster_description', '2026-12-11T00:00:00Z'),
(5, 'drop_vm_environments', '2026-12-11T00:00:00Z'),
(6, 'delete_unused_settings', '2026-12-11T00:00:00Z'),
(7, 'integrations_gitee_kind', '2026-12-11T00:00:00Z'),
(8, 'clean_gitlab_project', '2026-12-11T00:00:00Z'),
(9, 'remove_language_setting', '2026-12-11T00:00:00Z'),
(10, 'rename_build_step', '2026-12-11T00:00:00Z'),
(11, 'monitor_datasource_kind', '2026-12-11T00:00:00Z'),
(12, 'env_prd_dev_qas', '2026-12-11T00:00:00Z'),
(13, 'audit_log_indexes', '2026-12-11T00:00:00Z'),
-- 14~16 的结构已经直接写在本文件里（image_host、去掉 demo 列、releases.language），
-- 记录版本是为了让启动时的自动迁移不重复执行这几步。
(14, 'aiops_runs', '2026-12-13T00:00:00Z'),
(15, 'remove_demo_registry', '2026-12-13T00:00:00Z'),
(16, 'release_language', '2026-12-13T00:00:00Z');

ALTER TABLE releases MODIFY image VARCHAR(640) NOT NULL DEFAULT '',
  ADD COLUMN active_env VARCHAR(64) GENERATED ALWAYS AS
  (CASE WHEN status IN ('pending_approval','approved','deploying','rolling_back') THEN env ELSE NULL END) STORED,
  ADD UNIQUE KEY uk_release_active (service_id, active_env);
ALTER TABLE jobs ADD COLUMN worker_id VARCHAR(64) DEFAULT NULL,
  ADD COLUMN lease_until DATETIME(6) DEFAULT NULL,
  ADD COLUMN handler_started TINYINT(1) NOT NULL DEFAULT 1,
  ADD KEY idx_jobs_lease (status, lease_until);
INSERT INTO schema_migrations (version,name,applied_at) VALUES (17,'release_reliability',UTC_TIMESTAMP());

-- ===== 0018_outbox_and_attempts.sql =====
-- Transactional Outbox：业务状态变更与「待投递事件」写进同一个事务，
-- 由后台投递器异步写 release_events 并广播。进程在提交后崩溃也不会丢事件，
-- 代价是最多一次重复投递（at-least-once），前端按事件幂等展示即可。
CREATE TABLE IF NOT EXISTS outbox_events (
  id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  aggregate_type VARCHAR(32)  NOT NULL,
  aggregate_id   VARCHAR(64)  NOT NULL,
  event_type     VARCHAR(64)  NOT NULL,
  payload        MEDIUMTEXT   NOT NULL,
  status         VARCHAR(16)  NOT NULL DEFAULT 'pending',
  attempts       INT          NOT NULL DEFAULT 0,
  available_at   DATETIME(6)  NOT NULL,
  created_at     VARCHAR(40)  NOT NULL,
  dispatched_at  DATETIME(6)  DEFAULT NULL,
  last_error     TEXT         NOT NULL DEFAULT (''),
  PRIMARY KEY (id),
  KEY idx_outbox_pending (status, available_at, id),
  KEY idx_outbox_aggregate (aggregate_type, aggregate_id, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 任务最大尝试次数：毒任务不能无限重新领取，超过后收敛为 failed 交人工核对。
-- 默认 5 与「每次 Mock 外部系统一次的发布」量级匹配，可按需逐行调整。
ALTER TABLE jobs ADD COLUMN max_attempts INT NOT NULL DEFAULT 5 AFTER attempts;
INSERT INTO schema_migrations (version,name,applied_at) VALUES (18,'outbox_and_attempts',UTC_TIMESTAMP());

-- ===== 0019_pipeline_engine.sql =====
-- 第二阶段：独立 DAG Pipeline Engine。
--
-- 定义与执行分离：
--   pipelines           只存头信息，列表页不读大字段；
--   pipeline_versions   每次保存产生一个完整配置快照（config_json），永不修改；
--   pipeline_stages/steps 是快照的展开，供按阶段/步骤检索与审计；
--   pipeline_executions 保存 snapshot_json，历史执行按当时的定义回放。
CREATE TABLE IF NOT EXISTS pipelines (
  id             VARCHAR(64)  NOT NULL,
  name           VARCHAR(191) NOT NULL,
  description    VARCHAR(1024) NOT NULL DEFAULT '',
  enabled        TINYINT(1)   NOT NULL DEFAULT 1,
  latest_version INT          NOT NULL DEFAULT 0,
  created_at     VARCHAR(40)  NOT NULL,
  updated_at     VARCHAR(40)  NOT NULL,
  source_type       VARCHAR(16)  NOT NULL DEFAULT 'inline',
  source_service_id VARCHAR(64)  NOT NULL DEFAULT '',
  source_branch     VARCHAR(191) NOT NULL DEFAULT '',
  source_path       VARCHAR(255) NOT NULL DEFAULT '',
  source_commit     VARCHAR(64)  NOT NULL DEFAULT '',
  webhook_token     VARCHAR(64)  NOT NULL DEFAULT '',
  PRIMARY KEY (id),
  UNIQUE KEY uk_pipelines_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_versions (
  id          VARCHAR(64)  NOT NULL,
  pipeline_id VARCHAR(64)  NOT NULL,
  version     INT          NOT NULL,
  config_json MEDIUMTEXT   NOT NULL,
  config_hash CHAR(64)     NOT NULL DEFAULT '',
  source_yaml MEDIUMTEXT   NULL,
  note        VARCHAR(512) NOT NULL DEFAULT '',
  created_by  VARCHAR(64)  NOT NULL DEFAULT '',
  created_at  VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_pipeline_versions (pipeline_id, version),
  KEY idx_pipeline_versions_created (pipeline_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_stages (
  id         VARCHAR(64)  NOT NULL,
  version_id VARCHAR(64)  NOT NULL,
  stage_key  VARCHAR(64)  NOT NULL,
  name       VARCHAR(191) NOT NULL,
  seq        INT          NOT NULL DEFAULT 1,
  PRIMARY KEY (id),
  UNIQUE KEY uk_pipeline_stages (version_id, stage_key),
  KEY idx_pipeline_stages_order (version_id, seq)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_steps (
  id                VARCHAR(64)  NOT NULL,
  version_id        VARCHAR(64)  NOT NULL,
  stage_key         VARCHAR(64)  NOT NULL,
  step_key          VARCHAR(64)  NOT NULL,
  name              VARCHAR(191) NOT NULL,
  plugin            VARCHAR(191) NOT NULL DEFAULT '',
  needs_json        TEXT         NOT NULL DEFAULT (''),
  input_json        MEDIUMTEXT   NOT NULL DEFAULT (''),
  condition_expr    VARCHAR(512) NOT NULL DEFAULT '',
  retries           INT          NOT NULL DEFAULT 0,
  timeout_sec       INT          NOT NULL DEFAULT 0,
  continue_on_error TINYINT(1)   NOT NULL DEFAULT 0,
  approval          TINYINT(1)   NOT NULL DEFAULT 0,
  seq               INT          NOT NULL DEFAULT 1,
  PRIMARY KEY (id),
  UNIQUE KEY uk_pipeline_steps (version_id, step_key),
  KEY idx_pipeline_steps_stage (version_id, stage_key, seq)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_executions (
  id               VARCHAR(64)  NOT NULL,
  pipeline_id      VARCHAR(64)  NOT NULL,
  version_id       VARCHAR(64)  NOT NULL,
  pipeline_name    VARCHAR(191) NOT NULL DEFAULT '',
  version          INT          NOT NULL DEFAULT 0,
  status           VARCHAR(32)  NOT NULL,
  trigger_type     VARCHAR(32)  NOT NULL DEFAULT 'manual',
  actor            VARCHAR(64)  NOT NULL DEFAULT '',
  variables_json   MEDIUMTEXT   NOT NULL DEFAULT ('{}'),
  snapshot_json    MEDIUMTEXT   NOT NULL,
  cancel_requested TINYINT(1)   NOT NULL DEFAULT 0,
  error            TEXT         NOT NULL DEFAULT (''),
  created_at       VARCHAR(40)  NOT NULL,
  started_at       VARCHAR(40)  NOT NULL DEFAULT '',
  finished_at      VARCHAR(40)  NOT NULL DEFAULT '',
  PRIMARY KEY (id),
  KEY idx_pipeline_exec_pipeline (pipeline_id, created_at),
  KEY idx_pipeline_exec_status (status, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS stage_executions (
  id           VARCHAR(64)  NOT NULL,
  execution_id VARCHAR(64)  NOT NULL,
  stage_key    VARCHAR(64)  NOT NULL,
  name         VARCHAR(191) NOT NULL DEFAULT '',
  seq          INT          NOT NULL DEFAULT 1,
  status       VARCHAR(32)  NOT NULL,
  started_at   VARCHAR(40)  NOT NULL DEFAULT '',
  finished_at  VARCHAR(40)  NOT NULL DEFAULT '',
  PRIMARY KEY (id),
  UNIQUE KEY uk_stage_executions (execution_id, stage_key),
  KEY idx_stage_executions_order (execution_id, seq)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS step_executions (
  id                VARCHAR(64)  NOT NULL,
  execution_id      VARCHAR(64)  NOT NULL,
  stage_key         VARCHAR(64)  NOT NULL,
  step_key          VARCHAR(64)  NOT NULL,
  name              VARCHAR(191) NOT NULL DEFAULT '',
  plugin            VARCHAR(191) NOT NULL DEFAULT '',
  status            VARCHAR(32)  NOT NULL,
  attempts          INT          NOT NULL DEFAULT 0,
  continue_on_error TINYINT(1)   NOT NULL DEFAULT 0,
  started_at        VARCHAR(40)  NOT NULL DEFAULT '',
  finished_at       VARCHAR(40)  NOT NULL DEFAULT '',
  error             TEXT         NOT NULL DEFAULT (''),
  output_json       MEDIUMTEXT   NOT NULL DEFAULT (''),
  PRIMARY KEY (id),
  UNIQUE KEY uk_step_executions (execution_id, step_key),
  KEY idx_step_executions_stage (execution_id, stage_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_artifacts (
  id           VARCHAR(64)  NOT NULL,
  execution_id VARCHAR(64)  NOT NULL,
  step_key     VARCHAR(64)  NOT NULL DEFAULT '',
  name         VARCHAR(191) NOT NULL,
  kind         VARCHAR(32)  NOT NULL DEFAULT '',
  ref          VARCHAR(512) NOT NULL DEFAULT '',
  digest       VARCHAR(191) NOT NULL DEFAULT '',
  size         BIGINT       NOT NULL DEFAULT 0,
  created_at   VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  KEY idx_pipeline_artifacts (execution_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_approvals (
  id           VARCHAR(64)   NOT NULL,
  execution_id VARCHAR(64)   NOT NULL,
  step_key     VARCHAR(64)   NOT NULL,
  status       VARCHAR(16)   NOT NULL DEFAULT 'pending',
  requested_at VARCHAR(40)   NOT NULL,
  decided_at   VARCHAR(40)   NOT NULL DEFAULT '',
  decided_by   VARCHAR(64)   NOT NULL DEFAULT '',
  comment      VARCHAR(1024) NOT NULL DEFAULT '',
  PRIMARY KEY (id),
  UNIQUE KEY uk_pipeline_approvals (execution_id, step_key),
  KEY idx_pipeline_approvals_status (status, requested_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_variables (
  id          VARCHAR(64) NOT NULL,
  pipeline_id VARCHAR(64) NOT NULL,
  var_key     VARCHAR(64) NOT NULL,
  var_value   TEXT        NOT NULL DEFAULT (''),
  secret      TINYINT(1)  NOT NULL DEFAULT 0,
  updated_at  VARCHAR(40) NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_pipeline_variables (pipeline_id, var_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_events (
  seq          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  execution_id VARCHAR(64)  NOT NULL,
  type         VARCHAR(64)  NOT NULL,
  step_key     VARCHAR(64)  NOT NULL DEFAULT '',
  status       VARCHAR(32)  NOT NULL DEFAULT '',
  message      TEXT         NOT NULL DEFAULT (''),
  data_json    MEDIUMTEXT   NOT NULL DEFAULT ('{}'),
  created_at   VARCHAR(40)  NOT NULL,
  PRIMARY KEY (seq),
  KEY idx_pipeline_events (execution_id, seq)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT INTO schema_migrations (version,name,applied_at) VALUES (19,'pipeline_engine',UTC_TIMESTAMP());

CREATE TABLE pipeline_gitlab_deliveries (
  project_id VARCHAR(32) NOT NULL,
  delivery_id VARCHAR(128) COLLATE utf8mb4_bin NOT NULL,
  execution_id VARCHAR(64) NOT NULL,
  event_kind VARCHAR(32) NOT NULL,
  git_ref VARCHAR(255) NOT NULL,
  commit_sha VARCHAR(64) NOT NULL,
  created_at VARCHAR(40) NOT NULL,
  PRIMARY KEY (project_id, delivery_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
INSERT INTO schema_migrations (version,name,applied_at) VALUES (20,'pipeline_gitlab_webhook',UTC_TIMESTAMP());

-- ===== 0021_pipeline_as_code.sql =====
-- 流水线绑定代码仓库：读取仓库内 .ops-pipeline.yaml 并保存原始 YAML 供版本回溯；
-- pipeline_git_deliveries 以 (pipeline_id, commit_sha) 做推送触发幂等。
CREATE TABLE IF NOT EXISTS pipeline_git_deliveries (
  pipeline_id  VARCHAR(64)  NOT NULL,
  commit_sha   VARCHAR(64)  NOT NULL,
  branch       VARCHAR(191) NOT NULL DEFAULT '',
  execution_id VARCHAR(64)  NOT NULL,
  created_at   VARCHAR(40)  NOT NULL,
  PRIMARY KEY (pipeline_id, commit_sha)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT INTO schema_migrations (version,name,applied_at) VALUES (21,'pipeline_as_code',UTC_TIMESTAMP());

-- ===== 0022_build_toolchains.sql =====
-- 编译工具链从代码搬到数据库：同一个环境里 Java 8 与 Java 17、Node 16 与 Node 20
-- 往往同时存在，写死在代码里意味着改一次版本就要重新发版。
-- services 上再加三列做「服务级覆盖」：留空沿用工具链默认值，填了只影响这一个服务。
ALTER TABLE services
  ADD COLUMN build_image VARCHAR(512) NOT NULL DEFAULT '',
  ADD COLUMN build_commands TEXT NOT NULL DEFAULT (''),
  ADD COLUMN build_base_image VARCHAR(512) NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS build_toolchains (
  id             VARCHAR(64)  NOT NULL,
  language       VARCHAR(32)  NOT NULL,
  label          VARCHAR(128) NOT NULL DEFAULT '',
  container      VARCHAR(64)  NOT NULL DEFAULT '',
  image          VARCHAR(512) NOT NULL DEFAULT '',
  compile_cmds   TEXT         NOT NULL DEFAULT (''),
  base_image     VARCHAR(512) NOT NULL DEFAULT '',
  cache_image    VARCHAR(512) NOT NULL DEFAULT '',
  artifact_check VARCHAR(512) NOT NULL DEFAULT '',
  build_note     VARCHAR(512) NOT NULL DEFAULT '',
  sort           INT          NOT NULL DEFAULT 0,
  enabled        TINYINT(1)   NOT NULL DEFAULT 1,
  created_at     VARCHAR(40)  NOT NULL,
  updated_at     VARCHAR(40)  NOT NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_build_toolchains_language (language)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 初始数据 = 升级前代码里的五种工具链，行为不变；镜像地址按当前环境的内网 Harbor 填。
-- 换环境后在「构建工具链」页面改即可；要并存 Java 8，再新增一条 language=java8 的配置，
-- 然后把用 Java 8 的服务语言改成 java8（服务级覆盖只影响单个服务）。
INSERT INTO build_toolchains
  (id, language, label, container, image, compile_cmds, base_image, cache_image, artifact_check, build_note, sort, enabled, created_at, updated_at)
VALUES
  ('tc-java', 'java', 'Java (Maven)', 'maven', '192.168.2.102/demo/ci-maven:3.9-temurin-17',
   'if [ -f .mvn/ci-settings.xml ]; then mvn -B -ntp -s .mvn/ci-settings.xml clean package -DskipTests; else mvn -B -ntp clean package -DskipTests; fi',
   '192.168.2.102/demo/ci-jre:17', '',
   'ls -lh */target/*.jar 2>/dev/null || ls -lh target/*.jar 2>/dev/null || true',
   'Maven 编译打包，产物 jar 留在 workspace；运行镜像基于 ci-jre。', 10, 1,
   DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z'), DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z')),
  ('tc-node', 'node', 'Node (npm)', 'node', '192.168.2.102/demo/ci-node:20',
   'if [ ! -f package.json ]; then echo "!! 仓库根目录没有 package.json：语言可能选错，或前端在子目录"; exit 1; fi\nif [ -f package-lock.json ] || [ -f npm-shrinkwrap.json ]; then npm ci --no-audit --no-fund; else npm install --no-audit --no-fund; fi\nif npm run build; then :; else npm run build:prod; fi',
   '192.168.2.102/demo/ci-nginx:1.27', '',
   'ls -lh dist 2>/dev/null || true',
   'npm 安装依赖并构建，产物 dist 留在 workspace；运行镜像基于 ci-nginx。', 20, 1,
   DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z'), DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z')),
  ('tc-python', 'python', 'Python (pip)', 'python', '192.168.2.102/demo/ci-python:3.12',
   'pip install --no-cache-dir -r requirements.txt',
   '192.168.2.102/demo/ci-python:3.12', '',
   'python -m compileall -q . > /dev/null && echo "bytecode ok"',
   'pip 安装依赖并做字节码预编译；运行镜像基于同一套 ci-python。', 30, 1,
   DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z'), DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z')),
  ('tc-go', 'go', 'Go (go build)', 'go', '192.168.2.102/demo/ci-golang:1.23',
   'go build -trimpath -o bin/app ./...',
   '192.168.2.102/demo/ci-alpine:3.20', '',
   'ls -lh bin 2>/dev/null || true',
   'go build 输出静态二进制到 bin/app；运行镜像基于 ci-alpine。', 40, 1,
   DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z'), DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z')),
  ('tc-other', 'other', '其他 (Makefile)', 'build', '192.168.2.102/demo/ci-build-tools:1',
   'make build',
   '192.168.2.102/demo/ci-alpine:3.20', '',
   'ls -lh 2>/dev/null | head -20',
   '通用构建镜像，按仓库 Makefile 执行 make build。', 50, 1,
   DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z'), DATE_FORMAT(UTC_TIMESTAMP(3), '%Y-%m-%dT%H:%i:%s.000Z'));

INSERT INTO schema_migrations (version,name,applied_at) VALUES (22,'build_toolchains',UTC_TIMESTAMP());

-- ===== 0023_ssh_known_hosts.sql =====
-- SSH 主机指纹（TOFU）：首次连接登记公钥，后续严格比对，防止中间人截获密码。
CREATE TABLE IF NOT EXISTS ssh_known_hosts (
  address       VARCHAR(191) NOT NULL,
  key_type      VARCHAR(64)  NOT NULL,
  fingerprint   VARCHAR(128) NOT NULL,
  public_key    TEXT         NOT NULL,
  first_seen_at VARCHAR(40)  NOT NULL,
  last_seen_at  VARCHAR(40)  NOT NULL,
  PRIMARY KEY (address)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT IGNORE INTO schema_migrations (version,name,applied_at) VALUES (23,'ssh_known_hosts',UTC_TIMESTAMP());

CREATE TABLE IF NOT EXISTS pipeline_gitlab_hooks (
 pipeline_id VARCHAR(64) PRIMARY KEY, project_id VARCHAR(32) NOT NULL,
 git_ref VARCHAR(255) NOT NULL, token_hash BINARY(32) NOT NULL,
 enabled TINYINT(1) NOT NULL DEFAULT 0
 ) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
INSERT IGNORE INTO schema_migrations (version,name,applied_at) VALUES (24,'pipeline_gitlab_hooks',UTC_TIMESTAMP());
