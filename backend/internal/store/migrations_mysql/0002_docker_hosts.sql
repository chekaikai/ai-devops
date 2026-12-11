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
