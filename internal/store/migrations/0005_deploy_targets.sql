-- 双栈发布目标：同一张发布单可以选择发往 K8s 集群或纳管虚拟机。
--
-- target_json 存完整的 deploy.Target（不含任何凭据），凭据始终通过
-- k8s_clusters / hosts 的加密列按 ID 读取，发布单里只存引用。
-- dry_run 默认 1：不显式勾选「真实执行」时绝不触碰生产目标，
-- 避免「演示流水线」误改线上工作负载。

ALTER TABLE releases ADD COLUMN target_type TEXT NOT NULL DEFAULT 'vm';
ALTER TABLE releases ADD COLUMN target_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE releases ADD COLUMN dry_run    INTEGER NOT NULL DEFAULT 1;

CREATE INDEX idx_releases_target_type ON releases(target_type);
