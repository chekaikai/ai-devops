-- 虚拟机环境模块已下线：删除平台与台账两张表。
-- 若后续重新启用该模块，请新建迁移重新建表，不要修改历史迁移文件。
DROP TABLE IF EXISTS vm_instances;
DROP TABLE IF EXISTS vm_platforms;
