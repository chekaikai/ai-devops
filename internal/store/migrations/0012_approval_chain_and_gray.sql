-- 多级会签 + 灰度权重 + 指定版本回滚。

-- 1. 审批单增加「级次」字段：一条发布单对应一条会签链，逐级推进。
--    seq 表示当前走到第几级（从 1 开始），total 表示总级数。
--    total=1 时退化为原有单级审批，行为完全兼容。
ALTER TABLE approvals ADD COLUMN seq INTEGER NOT NULL DEFAULT 1;
ALTER TABLE approvals ADD COLUMN total INTEGER NOT NULL DEFAULT 1;
ALTER TABLE approvals ADD COLUMN level_name TEXT NOT NULL DEFAULT '';

-- 2. 发布单增加会签链配置（JSON 数组，形如 ["运营审批","运维审批","安全审批"]，
--    也可带具体审批人）。为空或 "[]" 表示单级审批。
ALTER TABLE releases ADD COLUMN approval_chain TEXT NOT NULL DEFAULT '';

-- 3. 灰度权重：发布单的灰度放量序列（JSON 数组，形如 [10,50,100]，百分比）。
--    空数组或 "[]" 表示一次性全量发布（不灰度）。
ALTER TABLE releases ADD COLUMN gray_weights TEXT NOT NULL DEFAULT '';

-- 4. 指定版本回滚：发布单标记回滚来源与目标版本。
--    rollback_from 指向被回滚的那条发布单 id；rollback_to_version 记录回滚目标版本。
ALTER TABLE releases ADD COLUMN rollback_from TEXT NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN rollback_to_version TEXT NOT NULL DEFAULT '';
