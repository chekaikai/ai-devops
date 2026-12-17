-- 结构对齐脚本（幂等）：把「迁移记录落后于实际结构」的半初始化库补齐到 v21。
--
-- 为什么需要它：
--   历史部署里出现过「手工补过部分列、但没有写 schema_migrations」的库，
--   典型表现是 releases.language 已存在而 schema_migrations 只到 13。
--   这种情况下直接执行 update_sql.sql 会在重复 ADD COLUMN 处中断，
--   后面的 0017/0018 永远跑不到。
--
-- 用法：
--   mysql -u <user> -p <db> < sql/repair_schema.sql
--
-- 特性：
--   - 每一段都先查 information_schema，已存在就跳过，可反复执行；
--   - 只补结构，不改业务数据；先备份再执行（mysqldump --single-transaction）；
--   - 执行完再跑 sql/update_sql.sql 中尚未执行的段落，或核对 schema_migrations。
--
-- 注意：本文件含 PREPARE/EXECUTE，请用 mysql CLI 执行，不要让应用层拆分执行。

-- ── 0014: aiops_runs ─────────────────────────────────────────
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

-- ── 0014: image_registries.image_host ────────────────────────
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='image_registries' AND column_name='image_host'),
  'SELECT 1',
  'ALTER TABLE image_registries ADD COLUMN image_host VARCHAR(255) NOT NULL DEFAULT '''' AFTER url');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

-- ── 0015: 移除演示仓库标记 ──────────────────────────────────
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='image_registries' AND column_name='demo'),
  'DELETE FROM image_registries WHERE demo = 1',
  'SELECT 1');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='image_registries' AND column_name='demo'),
  'ALTER TABLE image_registries DROP COLUMN demo',
  'SELECT 1');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

-- ── 0016: releases.language ─────────────────────────────────
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='releases' AND column_name='language'),
  'SELECT 1',
  'ALTER TABLE releases ADD COLUMN language VARCHAR(32) NOT NULL DEFAULT '''' AFTER pipeline');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

-- ── 0017: releases.image 扩宽 ───────────────────────────────
SET @sql = IF(
  (SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.columns
    WHERE table_schema=DATABASE() AND table_name='releases' AND column_name='image') >= 640,
  'SELECT 1',
  'ALTER TABLE releases MODIFY image VARCHAR(640) NOT NULL DEFAULT ''''');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

-- ── 0017: releases.active_env（生成列）+ 唯一键 ─────────────
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='releases' AND column_name='active_env'),
  'SELECT 1',
  'ALTER TABLE releases ADD COLUMN active_env VARCHAR(64) GENERATED ALWAYS AS (CASE WHEN status IN (''pending_approval'',''approved'',''deploying'',''rolling_back'') THEN env ELSE NULL END) STORED');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

-- 建唯一键前先查存量冲突：同服务同环境存在多条活动单时，ADD UNIQUE 会失败。
-- 这里不自动删数据，直接报错让运维决定保留哪一条（任务书要求升级前检查存量冲突）。
SET @dup = (SELECT COUNT(*) FROM (
  SELECT service_id, env FROM releases
   WHERE status IN ('pending_approval','approved','deploying','rolling_back')
   GROUP BY service_id, env HAVING COUNT(*) > 1
) AS d);
SET @sql = IF(@dup > 0,
  'SELECT CONCAT(''存在 '', @dup, '' 组同服务同环境的重复活动发布单，请先人工收敛后再加唯一键'') AS error',
  IF(EXISTS(SELECT 1 FROM information_schema.statistics
             WHERE table_schema=DATABASE() AND table_name='releases' AND index_name='uk_release_active'),
     'SELECT 1',
     'ALTER TABLE releases ADD UNIQUE KEY uk_release_active (service_id, active_env)'));
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

-- ── 0017: jobs 租约列 + 索引 ────────────────────────────────
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='jobs' AND column_name='worker_id'),
  'SELECT 1',
  'ALTER TABLE jobs ADD COLUMN worker_id VARCHAR(64) DEFAULT NULL');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='jobs' AND column_name='lease_until'),
  'SELECT 1',
  'ALTER TABLE jobs ADD COLUMN lease_until DATETIME(6) DEFAULT NULL');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='jobs' AND column_name='handler_started'),
  'SELECT 1',
  'ALTER TABLE jobs ADD COLUMN handler_started TINYINT(1) NOT NULL DEFAULT 1');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.statistics
         WHERE table_schema=DATABASE() AND table_name='jobs' AND index_name='idx_jobs_lease'),
  'SELECT 1',
  'ALTER TABLE jobs ADD KEY idx_jobs_lease (status, lease_until)');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

-- ── 0018: outbox_events ─────────────────────────────────────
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

-- ── 0018: jobs.max_attempts ─────────────────────────────────
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='jobs' AND column_name='max_attempts'),
  'SELECT 1',
  'ALTER TABLE jobs ADD COLUMN max_attempts INT NOT NULL DEFAULT 5 AFTER attempts');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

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

CREATE TABLE IF NOT EXISTS pipeline_gitlab_deliveries (
  project_id VARCHAR(32) NOT NULL,
  delivery_id VARCHAR(128) COLLATE utf8mb4_bin NOT NULL,
  execution_id VARCHAR(64) NOT NULL,
  event_kind VARCHAR(32) NOT NULL,
  git_ref VARCHAR(255) NOT NULL,
  commit_sha VARCHAR(64) NOT NULL,
  created_at VARCHAR(40) NOT NULL,
  PRIMARY KEY (project_id, delivery_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;


-- ── 0021: 流水线绑定代码仓库（pipelines.source_* / pipeline_versions.source_yaml）──
CREATE TABLE IF NOT EXISTS pipeline_git_deliveries (
  pipeline_id  VARCHAR(64)  NOT NULL,
  commit_sha   VARCHAR(64)  NOT NULL,
  branch       VARCHAR(191) NOT NULL DEFAULT '',
  execution_id VARCHAR(64)  NOT NULL,
  created_at   VARCHAR(40)  NOT NULL,
  PRIMARY KEY (pipeline_id, commit_sha)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='pipelines' AND column_name='source_type'),
  'SELECT 1',
  'ALTER TABLE pipelines ADD COLUMN source_type VARCHAR(16) NOT NULL DEFAULT ''inline''');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='pipelines' AND column_name='source_service_id'),
  'SELECT 1',
  'ALTER TABLE pipelines ADD COLUMN source_service_id VARCHAR(64) NOT NULL DEFAULT ''''');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='pipelines' AND column_name='source_branch'),
  'SELECT 1',
  'ALTER TABLE pipelines ADD COLUMN source_branch VARCHAR(191) NOT NULL DEFAULT ''''');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='pipelines' AND column_name='source_path'),
  'SELECT 1',
  'ALTER TABLE pipelines ADD COLUMN source_path VARCHAR(255) NOT NULL DEFAULT ''''');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='pipelines' AND column_name='source_commit'),
  'SELECT 1',
  'ALTER TABLE pipelines ADD COLUMN source_commit VARCHAR(64) NOT NULL DEFAULT ''''');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='pipelines' AND column_name='webhook_token'),
  'SELECT 1',
  'ALTER TABLE pipelines ADD COLUMN webhook_token VARCHAR(64) NOT NULL DEFAULT ''''');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;
SET @sql = IF(
  EXISTS(SELECT 1 FROM information_schema.columns
         WHERE table_schema=DATABASE() AND table_name='pipeline_versions' AND column_name='source_yaml'),
  'SELECT 1',
  'ALTER TABLE pipeline_versions ADD COLUMN source_yaml MEDIUMTEXT NULL');
PREPARE st FROM @sql; EXECUTE st; DEALLOCATE PREPARE st;

-- ── 迁移记录收敛到 v21 ──────────────────────────────────────
INSERT IGNORE INTO schema_migrations (version, name, applied_at) VALUES
  (14, 'aiops_runs', UTC_TIMESTAMP()),
  (15, 'remove_demo_registry', UTC_TIMESTAMP()),
  (16, 'release_language', UTC_TIMESTAMP()),
  (17, 'release_reliability', UTC_TIMESTAMP()),
  (18, 'outbox_and_attempts', UTC_TIMESTAMP()),
  (19, 'pipeline_engine', UTC_TIMESTAMP()),
  (20, 'pipeline_gitlab_webhook', UTC_TIMESTAMP()),
  (21, 'pipeline_as_code', UTC_TIMESTAMP());

-- 结构自检：以下结果必须全部为 1/PASS。
SELECT 'outbox_events' AS item, COUNT(*) = 1 AS ok FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='outbox_events'
UNION ALL SELECT 'jobs.max_attempts', COUNT(*) = 1 FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='jobs' AND column_name='max_attempts'
UNION ALL SELECT 'jobs.lease_until', COUNT(*) = 1 FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='jobs' AND column_name='lease_until'
UNION ALL SELECT 'releases.active_env', COUNT(*) = 1 FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='releases' AND column_name='active_env'
UNION ALL SELECT 'uk_release_active', COUNT(*) > 0 FROM information_schema.statistics
  WHERE table_schema=DATABASE() AND table_name='releases' AND index_name='uk_release_active'
UNION ALL SELECT 'pipeline_executions', COUNT(*) = 1 FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='pipeline_executions'
UNION ALL SELECT 'pipeline_events', COUNT(*) = 1 FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='pipeline_events'
UNION ALL SELECT 'pipeline_steps', COUNT(*) = 1 FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='pipeline_steps'
UNION ALL SELECT 'pipelines.source_type', COUNT(*) = 1 FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='pipelines' AND column_name='source_type'
UNION ALL SELECT 'pipelines.webhook_token', COUNT(*) = 1 FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='pipelines' AND column_name='webhook_token'
UNION ALL SELECT 'pipeline_versions.source_yaml', COUNT(*) = 1 FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='pipeline_versions' AND column_name='source_yaml'
UNION ALL SELECT 'pipeline_gitlab_deliveries', COUNT(*) = 1 FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='pipeline_gitlab_deliveries'
UNION ALL SELECT 'pipeline_git_deliveries', COUNT(*) = 1 FROM information_schema.tables
  WHERE table_schema=DATABASE() AND table_name='pipeline_git_deliveries';
