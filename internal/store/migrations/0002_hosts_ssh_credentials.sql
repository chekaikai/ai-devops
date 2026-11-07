-- 每台主机独立的 SSH 连接凭据；空值表示回退 .env 的全局 METRICS_SSH_*
-- 注意：ssh_password 列名沿用 Node 版，但 Go 版写入的是 AES-256-GCM 密文，
-- 格式为 enc:v1:<iv>:<tag>:<ciphertext>。明文行会在启动时被就地加密。
ALTER TABLE hosts ADD COLUMN ssh_user     TEXT NOT NULL DEFAULT '';
ALTER TABLE hosts ADD COLUMN ssh_password TEXT NOT NULL DEFAULT '';
ALTER TABLE hosts ADD COLUMN ssh_port     INTEGER NOT NULL DEFAULT 0;
