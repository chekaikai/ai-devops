-- 外部系统集成、K8s 集群、自定义监控数据源、监控面板、AIOps 发现。
--
-- 全部凭据列（secret / token / kubeconfig）都存 AES-256-GCM 密文（enc:v1: 前缀），
-- 与 hosts.ssh_password 使用同一把 CREDENTIAL_KEY，读取时经 cryptox 解密。
-- 数据库被拷走不等于外部系统被接管，这是与 Node 版最大的安全差别。

CREATE TABLE integrations (
  id              TEXT PRIMARY KEY,
  kind            TEXT NOT NULL CHECK (kind IN ('jenkins','gitlab')),
  name            TEXT NOT NULL,
  base_url        TEXT NOT NULL,
  username        TEXT NOT NULL DEFAULT '',
  secret          TEXT NOT NULL DEFAULT '',
  verify_ssl      INTEGER NOT NULL DEFAULT 1,
  enabled         INTEGER NOT NULL DEFAULT 1,
  last_status     TEXT NOT NULL DEFAULT 'unknown',
  last_checked_at TEXT,
  last_error      TEXT NOT NULL DEFAULT '',
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL,
  UNIQUE (kind, name)
);

CREATE TABLE k8s_clusters (
  id                TEXT PRIMARY KEY,
  name              TEXT NOT NULL UNIQUE,
  api_server        TEXT NOT NULL,
  auth_type         TEXT NOT NULL DEFAULT 'token',
  token             TEXT NOT NULL DEFAULT '',
  kubeconfig        TEXT NOT NULL DEFAULT '',
  ca_cert           TEXT NOT NULL DEFAULT '',
  skip_tls_verify   INTEGER NOT NULL DEFAULT 0,
  default_namespace TEXT NOT NULL DEFAULT 'default',
  enabled           INTEGER NOT NULL DEFAULT 1,
  last_status       TEXT NOT NULL DEFAULT 'unknown',
  last_checked_at   TEXT,
  last_error        TEXT NOT NULL DEFAULT '',
  created_at        TEXT NOT NULL,
  updated_at        TEXT NOT NULL
);

CREATE TABLE prom_datasources (
  id              TEXT PRIMARY KEY,
  name            TEXT NOT NULL UNIQUE,
  base_url        TEXT NOT NULL,
  auth_type       TEXT NOT NULL DEFAULT 'none',
  username        TEXT NOT NULL DEFAULT '',
  secret          TEXT NOT NULL DEFAULT '',
  is_default      INTEGER NOT NULL DEFAULT 0,
  enabled         INTEGER NOT NULL DEFAULT 1,
  last_status     TEXT NOT NULL DEFAULT 'unknown',
  last_checked_at TEXT,
  last_error      TEXT NOT NULL DEFAULT '',
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL
);

CREATE TABLE monitor_panels (
  id            TEXT PRIMARY KEY,
  datasource_id TEXT NOT NULL REFERENCES prom_datasources(id) ON DELETE CASCADE,
  title         TEXT NOT NULL,
  query         TEXT NOT NULL,
  unit          TEXT NOT NULL DEFAULT '',
  kind          TEXT NOT NULL DEFAULT 'line',
  span          INTEGER NOT NULL DEFAULT 1,
  sort          INTEGER NOT NULL DEFAULT 0,
  warn          REAL NOT NULL DEFAULT 0,
  crit          REAL NOT NULL DEFAULT 0,
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);
CREATE INDEX idx_monitor_panels_ds ON monitor_panels(datasource_id, sort);

CREATE TABLE aiops_findings (
  id          TEXT PRIMARY KEY,
  fingerprint TEXT NOT NULL UNIQUE,
  title       TEXT NOT NULL,
  severity    TEXT NOT NULL,
  category    TEXT NOT NULL,
  target      TEXT NOT NULL,
  metric      TEXT NOT NULL DEFAULT '',
  value       REAL NOT NULL DEFAULT 0,
  threshold   REAL NOT NULL DEFAULT 0,
  evidence    TEXT NOT NULL DEFAULT '',
  analysis    TEXT NOT NULL DEFAULT '',
  suggestion  TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL DEFAULT 'open',
  detected_at TEXT NOT NULL,
  updated_at  TEXT NOT NULL
);
CREATE INDEX idx_aiops_status ON aiops_findings(status, detected_at DESC);

-- 服务与集成的绑定：发布时第 2 步走服务绑定的 Jenkins，
-- 创建发布单时可以从绑定的 GitLab 项目拉取分支最新提交。
ALTER TABLE services ADD COLUMN jenkins_integration_id TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN gitlab_integration_id  TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN gitlab_project       TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN default_branch        TEXT NOT NULL DEFAULT 'master';
