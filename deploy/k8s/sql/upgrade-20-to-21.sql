-- 0021: 流水线即代码（.ops-pipeline.yaml 绑定仓库）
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
