-- 发布步骤名去掉具体 CI 产品名，统一叫「构建镜像」。
UPDATE release_steps SET name = '构建镜像' WHERE name = 'Jenkins 构建';
