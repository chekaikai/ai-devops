-- v6：镜像仓库纳管 + 一键重新发布。
--
-- 1) image_registries 保存连接配置，password 与平台其它凭据一样走 AES-256-GCM，
--    绝不以明文落库；列表与详情接口只回传 hasCredential，不回传密文。
-- 2) demo=1 是平台自带的示例条目，明确标记为「演示数据」，客户端不会真的发起
--    外部请求；它的作用是让界面在没接真实仓库时也能演示，且不会被误认为真实。
-- 3) releases 增加三个字段：
--    - skip_build：代码仓库已是最新、镜像已存在时跳过 Jenkins 构建阶段；
--    - registry_id：本次镜像来源，用于在执行期校验 tag 是否真的存在；
--    - redeploy_from：一键重新发布所复用的模板发布单，保留可追溯链路。
--    三列都带默认值，历史发布单一律按「走构建 / 未绑定仓库 / 非重新发布」解释。

CREATE TABLE IF NOT EXISTS image_registries (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    kind            TEXT NOT NULL DEFAULT 'docker',
    url             TEXT NOT NULL,
    username        TEXT NOT NULL DEFAULT '',
    password        TEXT NOT NULL DEFAULT '',
    project         TEXT NOT NULL DEFAULT '',
    insecure_tls    INTEGER NOT NULL DEFAULT 0,
    is_default      INTEGER NOT NULL DEFAULT 0,
    demo            INTEGER NOT NULL DEFAULT 0,
    enabled         INTEGER NOT NULL DEFAULT 1,
    last_status     TEXT NOT NULL DEFAULT 'unknown',
    last_checked_at TEXT,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_image_registries_default ON image_registries(is_default);

INSERT OR IGNORE INTO image_registries
    (id, name, kind, url, username, password, project, insecure_tls, is_default, demo,
     enabled, last_status, last_checked_at, last_error, created_at, updated_at)
VALUES
    ('demo-registry', '示例仓库（演示数据）', 'harbor', 'https://demo.registry.invalid',
     'demo', '', 'library', 0, 1, 1, 1, 'unknown', NULL, '', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z');

ALTER TABLE releases ADD COLUMN skip_build    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE releases ADD COLUMN registry_id   TEXT    NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN redeploy_from TEXT    NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_releases_redeploy_from ON releases(redeploy_from);
