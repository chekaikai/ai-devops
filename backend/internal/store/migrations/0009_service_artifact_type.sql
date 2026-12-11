-- 服务目录增加「制品类型」：虚拟机发布不再假设一定用镜像。
-- image = 拉镜像跑容器（原有行为）；jar / war = 下发 Java 包后用 java -jar 或容器/中间件部署。
ALTER TABLE services ADD COLUMN artifact_type TEXT NOT NULL DEFAULT 'image';
