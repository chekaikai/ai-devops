-- 数据源类型：prometheus（PromQL）或 grafana（仪表盘嵌入）。
ALTER TABLE prom_datasources
  ADD COLUMN kind VARCHAR(32) NOT NULL DEFAULT 'prometheus' AFTER name;
