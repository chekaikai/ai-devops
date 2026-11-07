-- 一键重新发布时允许换镜像（换 tag 或换仓库），因此「本次发布使用的镜像」
-- 必须成为发布单自己的属性，而不是每次由 target + version 现算：
--   1. 镜像 tag 未必等于语义化版本号（latest / 20261107-abc1234 都常见）；
--   2. 历史单的镜像一旦记录，就不该因仓库地址或服务 key 改动而变化。
-- 空串表示历史数据，读取时回落到 target.imageRepo + version 计算。
ALTER TABLE releases ADD COLUMN image TEXT NOT NULL DEFAULT '';
