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
  PRIMARY KEY (id),
  UNIQUE KEY uk_pipelines_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS pipeline_versions (
  id          VARCHAR(64)  NOT NULL,
  pipeline_id VARCHAR(64)  NOT NULL,
  version     INT          NOT NULL,
  config_json MEDIUMTEXT   NOT NULL,
  config_hash CHAR(64)     NOT NULL DEFAULT '',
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
