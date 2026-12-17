-- v17 -> v18：Transactional Outbox + 任务最大尝试次数
--
-- 前提（升级前必须确认）：
--   1. SELECT MAX(version) FROM schema_migrations;  结果应为 17；
--      若小于 17，请先按你的版本线执行 deploy/k8s/sql/upgrade-16-to-17.sql；
--      若结构比记录更靠前（历史手工补过列），先执行 backend/sql/repair_schema.sql。
--   2. 已排空任务队列并停掉所有旧 Worker（任务书要求，避免租约语义切换期互相干扰）。
--   3. 已使用 mysqldump --single-transaction 备份。
--
-- 本脚本可重复执行（CREATE TABLE IF NOT EXISTS + INSERT IGNORE），
-- 但 ALTER TABLE ADD COLUMN 不支持 IF NOT EXISTS：
-- 重复执行会报 1060 Duplicate column，属于「已经升级过」的正常提示。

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

ALTER TABLE jobs ADD COLUMN max_attempts INT NOT NULL DEFAULT 5 AFTER attempts;

INSERT IGNORE INTO schema_migrations (version, name, applied_at)
  VALUES (18, 'outbox_and_attempts', UTC_TIMESTAMP());

SELECT MAX(version) AS schema_version FROM schema_migrations;
