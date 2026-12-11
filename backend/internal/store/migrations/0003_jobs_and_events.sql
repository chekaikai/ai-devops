-- 可恢复的任务队列。
--
-- 为什么需要这张表：上一版把「正在执行的发布」只放在进程内存的 Set 里，
-- 进程一旦重启，处于 deploying 的发布单就永久卡住，只能人工改库。
-- 把任务落到表里以后，至少能确定它是「未开始」「执行中」还是「已被中断」，
-- 从而在启动时把中断的任务收敛成可重试的失败态。
CREATE TABLE jobs (
  id               TEXT PRIMARY KEY,
  kind             TEXT NOT NULL,              -- release | config_deploy
  ref_id           TEXT NOT NULL,              -- 业务主键：release_id / deployment_id
  status           TEXT NOT NULL,              -- queued | running | succeeded | failed | cancelled
  attempts         INTEGER NOT NULL DEFAULT 0,
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  error            TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL
);

CREATE INDEX idx_jobs_status ON jobs(status, created_at);
CREATE INDEX idx_jobs_ref ON jobs(kind, ref_id);

-- SSE 事件流水。
--
-- 上一版的进度推送是纯内存广播：客户端断线重连就丢掉中间所有日志，
-- 刷新页面后还要靠「重新拉一次详情」补齐，而详情里只有每步的最终汇总。
-- 事件落库后可以用 Last-Event-ID 精确回放，重连不再丢日志。
CREATE TABLE release_events (
  seq        INTEGER PRIMARY KEY AUTOINCREMENT,
  release_id TEXT NOT NULL,
  payload    TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE INDEX idx_release_events_release ON release_events(release_id, seq);
