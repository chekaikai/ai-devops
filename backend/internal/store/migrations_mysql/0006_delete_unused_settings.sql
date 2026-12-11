-- 清理已经失效的全局设置项。
--
-- 这些键此前只在设置页展示，运行时读取的仍是环境变量，改动不会生效：
--   adapter_mode / metrics_backend / config_deploy_backend / platform_build
--   platform_name / platform_logo / default_env
--   access_token_ttl / refresh_token_ttl_days / allow_registration / cors_origins
-- 对应代码已删除，这里同步清掉历史数据，避免以后误以为它们还在生效。
DELETE FROM settings WHERE setting_key IN (
  'adapter_mode',
  'metrics_backend',
  'config_deploy_backend',
  'platform_build',
  'platform_name',
  'platform_logo',
  'default_env',
  'access_token_ttl',
  'refresh_token_ttl_days',
  'allow_registration',
  'cors_origins'
);
