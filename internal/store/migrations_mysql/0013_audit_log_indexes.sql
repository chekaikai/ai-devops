-- 审计列表支持按操作人 / 操作类型 / 目标对象过滤，并统一按时间倒序取当页。
-- 之前只有 created_at 单列索引：带过滤条件时优化器只能全表扫描再 filesort，
-- 审计表随运行时间增长会明显拖慢列表与 COUNT(*)。
CREATE INDEX idx_audit_actor ON audit_logs (actor_id, created_at DESC);
CREATE INDEX idx_audit_action ON audit_logs (action, created_at DESC);
CREATE INDEX idx_audit_target ON audit_logs (target_id, created_at DESC);