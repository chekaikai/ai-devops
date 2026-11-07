-- 核心表结构。与 Node 版 v1 完全一致：
-- 保持 schema 不变，Go 版才能直接接管现有的 platform.db 数据。
CREATE TABLE users (
  id            TEXT PRIMARY KEY,
  email         TEXT NOT NULL UNIQUE,
  name          TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  role          TEXT NOT NULL CHECK (role IN ('admin','operator','approver','viewer')),
  created_at    TEXT NOT NULL
);

CREATE TABLE refresh_tokens (
  id          TEXT PRIMARY KEY,
  user_id     TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash  TEXT NOT NULL UNIQUE,
  expires_at  TEXT NOT NULL,
  revoked_at  TEXT,
  replaced_by TEXT,
  created_at  TEXT NOT NULL
);
CREATE INDEX idx_refresh_tokens_user ON refresh_tokens(user_id);

CREATE TABLE hosts (
  id            TEXT PRIMARY KEY,
  name          TEXT NOT NULL UNIQUE,
  ip            TEXT NOT NULL,
  env           TEXT NOT NULL,
  group_name    TEXT NOT NULL,
  os            TEXT NOT NULL DEFAULT 'CentOS 7.9',
  cpu_cores     INTEGER NOT NULL DEFAULT 4,
  mem_mb        INTEGER NOT NULL DEFAULT 8192,
  status        TEXT NOT NULL DEFAULT 'online',
  agent_version TEXT NOT NULL DEFAULT 'node_exporter 1.7.0',
  last_seen     TEXT,
  created_at    TEXT NOT NULL
);
CREATE INDEX idx_hosts_env ON hosts(env);

CREATE TABLE services (
  id               TEXT PRIMARY KEY,
  key              TEXT NOT NULL UNIQUE,
  name             TEXT NOT NULL,
  owner            TEXT NOT NULL,
  repo_url         TEXT NOT NULL DEFAULT '',
  jenkins_job      TEXT NOT NULL,
  runtime          TEXT NOT NULL DEFAULT 'java',
  deploy_mode      TEXT NOT NULL DEFAULT 'ansible',
  health_check_url TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL
);

CREATE TABLE service_targets (
  id            TEXT PRIMARY KEY,
  service_id    TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  env           TEXT NOT NULL,
  ansible_group TEXT NOT NULL,
  port          INTEGER NOT NULL DEFAULT 8080,
  replicas      INTEGER NOT NULL DEFAULT 1,
  created_at    TEXT NOT NULL,
  UNIQUE (service_id, env)
);

CREATE TABLE releases (
  id                TEXT PRIMARY KEY,
  service_id        TEXT NOT NULL REFERENCES services(id),
  env               TEXT NOT NULL,
  version           TEXT NOT NULL,
  branch            TEXT NOT NULL DEFAULT 'master',
  commit_sha        TEXT NOT NULL DEFAULT '',
  status            TEXT NOT NULL,
  requested_by      TEXT NOT NULL,
  requested_by_name TEXT NOT NULL,
  approved_by       TEXT,
  approved_by_name  TEXT,
  approved_at       TEXT,
  reject_reason     TEXT,
  jenkins_build_no  INTEGER,
  failure_reason    TEXT,
  started_at        TEXT,
  finished_at       TEXT,
  created_at        TEXT NOT NULL,
  updated_at        TEXT NOT NULL
);
CREATE INDEX idx_releases_service ON releases(service_id, env);
CREATE INDEX idx_releases_status ON releases(status);

CREATE TABLE release_steps (
  id          TEXT PRIMARY KEY,
  release_id  TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
  seq         INTEGER NOT NULL,
  name        TEXT NOT NULL,
  status      TEXT NOT NULL DEFAULT 'pending',
  detail      TEXT NOT NULL DEFAULT '',
  started_at  TEXT,
  finished_at TEXT
);
CREATE INDEX idx_release_steps_release ON release_steps(release_id, seq);

CREATE TABLE approvals (
  id                TEXT PRIMARY KEY,
  release_id        TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
  status            TEXT NOT NULL,
  requested_by      TEXT NOT NULL,
  requested_by_name TEXT NOT NULL,
  decided_by        TEXT,
  decided_by_name   TEXT,
  comment           TEXT NOT NULL DEFAULT '',
  decided_at        TEXT,
  created_at        TEXT NOT NULL
);
CREATE INDEX idx_approvals_status ON approvals(status);

CREATE TABLE configs (
  id         TEXT PRIMARY KEY,
  service_id TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  env        TEXT NOT NULL,
  name       TEXT NOT NULL,
  format     TEXT NOT NULL DEFAULT 'yaml',
  content    TEXT NOT NULL DEFAULT '',
  version    INTEGER NOT NULL DEFAULT 1,
  updated_by TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (service_id, env, name)
);

CREATE TABLE config_deployments (
  id              TEXT PRIMARY KEY,
  config_id       TEXT NOT NULL REFERENCES configs(id) ON DELETE CASCADE,
  service_id      TEXT NOT NULL,
  env             TEXT NOT NULL,
  status          TEXT NOT NULL,
  target_group    TEXT NOT NULL,
  operator_id     TEXT NOT NULL,
  operator_name   TEXT NOT NULL,
  ansible_task_id TEXT,
  output          TEXT NOT NULL DEFAULT '',
  created_at      TEXT NOT NULL,
  finished_at     TEXT
);
CREATE INDEX idx_config_deployments_config ON config_deployments(config_id);

CREATE TABLE audit_logs (
  id          TEXT PRIMARY KEY,
  actor_id    TEXT NOT NULL,
  actor_name  TEXT NOT NULL,
  action      TEXT NOT NULL,
  target_type TEXT NOT NULL,
  target_id   TEXT NOT NULL,
  detail      TEXT NOT NULL DEFAULT '',
  ip          TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL
);
CREATE INDEX idx_audit_created ON audit_logs(created_at DESC);
