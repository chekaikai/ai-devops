-- 平台级 CI/CD：服务目录增加「平台内构建」配置，不依赖外部 Jenkins。
--   dockerfile_path  仓库内 Dockerfile 相对路径，空串表示用根目录 Dockerfile。
--   build_args       构建参数（JSON 数组，形如 ["K=V","A=B"]），可空。
--   git_credential   git 私有仓库访问凭据（密文，user:token 或 token），
--                    复用 CREDENTIAL_KEY 加密；留空表示公开仓库或走 GitLab 集成。
ALTER TABLE services ADD COLUMN dockerfile_path TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN build_args TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN git_credential TEXT NOT NULL DEFAULT '';
