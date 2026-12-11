-- 集成类型新增 gitee（码云）。
-- 0001 基线里的 CHECK 只允许 jenkins / gitlab，这里替换约束。
-- MySQL 8.0.16+ 支持 DROP CHECK；约束名沿用基线定义的名字。
ALTER TABLE integrations DROP CHECK chk_integrations_kind;

ALTER TABLE integrations
  ADD CONSTRAINT chk_integrations_kind CHECK (kind IN ('jenkins','gitlab','gitee'));
