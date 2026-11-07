-- AIOps 智能体配置：让「自定义模型」与「自定义 MCP agent」不再写死在 .env 里，
-- 而是作为平台数据落库、可在界面增删改，API Key 用 AES-256-GCM 加密存储。

-- 自定义模型（OpenAI 兼容 chat/completions 接口）。
-- 多个 provider 可并存，通过 is_default 指定巡检时优先使用哪个。
CREATE TABLE aiops_models (
  id           TEXT PRIMARY KEY,
  name         TEXT NOT NULL,
  base_url     TEXT NOT NULL,
  api_key      TEXT NOT NULL DEFAULT '',
  model        TEXT NOT NULL,
  timeout_ms   INTEGER NOT NULL DEFAULT 20000,
  is_default   INTEGER NOT NULL DEFAULT 0,
  enabled      INTEGER NOT NULL DEFAULT 1,
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL
);

-- 自定义 MCP agent（Model Context Protocol 兼容的远程 agent）。
-- transport 决定如何连：sse = 打开 SSE 事件流（最常用），http = 走普通 JSON-RPC POST。
CREATE TABLE aiops_mcp_agents (
  id           TEXT PRIMARY KEY,
  name         TEXT NOT NULL,
  transport    TEXT NOT NULL DEFAULT 'sse',
  url          TEXT NOT NULL,
  token        TEXT NOT NULL DEFAULT '',
  description  TEXT NOT NULL DEFAULT '',
  enabled      INTEGER NOT NULL DEFAULT 1,
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL
);
