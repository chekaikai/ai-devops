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
