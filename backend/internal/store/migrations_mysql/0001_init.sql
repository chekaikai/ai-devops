-- MySQL 8.0.19+ 基线结构。
--
-- 这里把 SQLite 时代的 v1–v14 折叠成一份最终结构：
--   1. 新环境直接建出「当前版本」的表，不再重放十几条 ALTER；
--   2. 旧库迁移用 cmd/migrate-sqlite-to-mysql 逐表搬运数据；
--   3. 旧的 SQLite 迁移文件保留在 internal/store/migrations/sqlite_legacy/
--      仅作历史参考，不参与 MySQL 初始化。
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

CREATE TABLE image_registries (
  id              VARCHAR(64)  NOT NULL,
  name            VARCHAR(191) NOT NULL,
  kind            VARCHAR(32)  NOT NULL DEFAULT 'docker',
  url             VARCHAR(512) NOT NULL,
  username        VARCHAR(255) NOT NULL DEFAULT '',
  password        TEXT         NOT NULL DEFAULT (''),
  project         VARCHAR(255) NOT NULL DEFAULT '',
  insecure_tls    TINYINT(1)   NOT NULL DEFAULT 0,
  is_default      TINYINT(1)   NOT NULL DEFAULT 0,
  demo            TINYINT(1)   NOT NULL DEFAULT 0,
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

-- 平台自带的示例镜像仓库：demo=1 明确标记为演示数据，客户端不会真的发起外部请求。
INSERT IGNORE INTO image_registries
  (id, name, kind, url, username, password, project, insecure_tls, is_default, demo,
   enabled, last_status, last_checked_at, last_error, created_at, updated_at)
VALUES
  ('demo-registry', '示例仓库（演示数据）', 'harbor', 'https://demo.registry.invalid',
   'demo', '', 'library', 0, 1, 1, 1, 'unknown', NULL, '',
   '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z');
