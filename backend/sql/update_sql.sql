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
-- 版本号与顺序：0002 → 0004 → ... → 0018。
--
-- 若目标库的实际结构比 schema_migrations 记录更靠前（历史手工补过列），
-- 请先执行 sql/repair_schema.sql 做幂等对齐，再回到本文件。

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

-- v16 -> v17; drain workers before applying.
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
-- 由后台投递器异步写 release_events 并广播。提交后进程崩溃也不会丢事件，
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
ALTER TABLE pipelines
  ADD COLUMN source_type VARCHAR(16) NOT NULL DEFAULT 'inline',
  ADD COLUMN source_service_id VARCHAR(64) NOT NULL DEFAULT '',
  ADD COLUMN source_branch VARCHAR(191) NOT NULL DEFAULT '',
  ADD COLUMN source_path VARCHAR(255) NOT NULL DEFAULT '',
  ADD COLUMN source_commit VARCHAR(64) NOT NULL DEFAULT '',
  ADD COLUMN webhook_token VARCHAR(64) NOT NULL DEFAULT '';

ALTER TABLE pipeline_versions ADD COLUMN source_yaml MEDIUMTEXT NULL;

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
