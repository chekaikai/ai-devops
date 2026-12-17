ALTER TABLE releases MODIFY image VARCHAR(640) NOT NULL DEFAULT '',
  ADD COLUMN active_env VARCHAR(64) GENERATED ALWAYS AS
  (CASE WHEN status IN ('pending_approval','approved','deploying','rolling_back') THEN env ELSE NULL END) STORED,
  ADD UNIQUE KEY uk_release_active (service_id, active_env);
ALTER TABLE jobs ADD COLUMN worker_id VARCHAR(64) DEFAULT NULL,
  ADD COLUMN lease_until DATETIME(6) DEFAULT NULL,
  ADD COLUMN handler_started TINYINT(1) NOT NULL DEFAULT 1,
  ADD KEY idx_jobs_lease (status, lease_until);
INSERT INTO schema_migrations (version,name,applied_at) VALUES (17,'release_reliability',UTC_TIMESTAMP());
