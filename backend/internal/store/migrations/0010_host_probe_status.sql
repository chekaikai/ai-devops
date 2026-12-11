-- 主机探测结果落库：巡检要能感知「SSH 探测失败」这类真实失联，
-- 不能只依赖创建时写死、之后不再更新的 status 字段。
ALTER TABLE hosts ADD COLUMN last_probe_at TEXT DEFAULT '';
ALTER TABLE hosts ADD COLUMN last_probe_status TEXT DEFAULT '';
ALTER TABLE hosts ADD COLUMN last_probe_error TEXT DEFAULT '';
