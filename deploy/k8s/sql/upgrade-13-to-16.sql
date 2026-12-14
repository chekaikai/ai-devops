-- 升级补丁：schema_migrations 13 → 16
--
-- 适用：库停在 13（audit_log_indexes），而代码已用到 0014~0016 的结构。
-- 症状：/api/registries、/api/registries/options、/api/releases 返回 500，
--       日志里是 Error 1054 (42S22): Unknown column 'image_host' / 'r.language'。
--
-- 用法（一次性执行，非幂等，已升级过的库不要重复跑）：
--   mysql --ssl-mode=DISABLED -h 172.16.111.49 -u test -p test < upgrade-13-to-16.sql
--
-- 执行前先备份：
--   mysqldump --ssl-mode=DISABLED -h 172.16.111.49 -u test -p \
--     --single-transaction --no-tablespaces --set-gtid-purged=OFF test > test-backup.sql

-- ===== 0014 aiops_runs（巡检历史留档）=====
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

-- ===== 0014.5 镜像仓库：管理地址与镜像地址分离 =====
ALTER TABLE image_registries ADD COLUMN image_host VARCHAR(255) NOT NULL DEFAULT '' AFTER url;

-- ===== 0015 移除演示仓库与 demo 标记 =====
DELETE FROM image_registries WHERE demo = 1;
ALTER TABLE image_registries DROP COLUMN demo;

-- ===== 0016 发布单记录本次选择的语言 =====
ALTER TABLE releases ADD COLUMN language VARCHAR(32) NOT NULL DEFAULT '' AFTER pipeline;

-- ===== 记录版本 =====
INSERT INTO schema_migrations (version, name, applied_at) VALUES
(14, 'aiops_runs', '2026-12-14T02:10:00Z'),
(15, 'remove_demo_registry', '2026-12-14T02:10:00Z'),
(16, 'release_language', '2026-12-14T02:10:00Z');
