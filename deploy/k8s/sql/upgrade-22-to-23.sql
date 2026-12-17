-- 0023: SSH 主机指纹（TOFU）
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
