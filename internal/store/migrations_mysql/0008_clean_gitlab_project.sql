-- 绑定里粘贴过带 .git 的克隆路径（如 owner/repo.git），API 拼出来会 404。
-- 这里把历史数据统一成 owner/repo；带完整 URL 的由后端调用时归一化。
UPDATE services
SET gitlab_project = TRIM(TRAILING '.git' FROM gitlab_project)
WHERE gitlab_project LIKE '%.git';
