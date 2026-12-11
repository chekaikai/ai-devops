-- 环境统一为 prd / dev / qas。
UPDATE hosts SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

UPDATE service_targets SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

UPDATE releases SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

UPDATE configs SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;

UPDATE config_deployments SET env = CASE env
  WHEN 'prod' THEN 'prd' WHEN 'staging' THEN 'qas' WHEN 'test' THEN 'dev' ELSE env END;
