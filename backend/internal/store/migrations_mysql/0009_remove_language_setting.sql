-- 界面语言已移到右上角账户菜单，不再通过「系统设置」维护。
DELETE FROM settings WHERE setting_key = 'language';
