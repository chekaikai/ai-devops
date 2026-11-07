-- 发布单保存自定义 Jenkinsfile 快照。
-- pipeline 为空串表示「用平台默认生成」，非空则是用户在发布表单里编辑过、
-- 需要原样存档留痕（详情页可回看、下次发布可继续沿用）的那一份。
ALTER TABLE releases ADD COLUMN pipeline TEXT NOT NULL DEFAULT '';
