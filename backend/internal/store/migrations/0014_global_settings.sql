-- 全局设置：运行时可改、落库立即生效，无需重启。
-- 采用 key-value 结构，一行一个配置项，方便后续增删字段而不改表结构。
-- 值统一存为字符串，敏感项（如 SMTP 密码、机器人密钥）由业务层自行处理。
CREATE TABLE IF NOT EXISTS settings (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
