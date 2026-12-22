-- CI sessions: a coding agent's own machine (a Claude cloud session) runs
-- the jobs of its own pull request (docs/cloud-sessions.md).
--
-- A session is an ordinary backend row of kind 'session' for as long as it
-- is attached, so slots, instances and the reaper work unchanged. When it
-- ends the row stays, disabled, because finished jobs still name it.

-- Keys that let a machine attach. Only the hash is stored. (`sessions` is
-- already the dashboard's sign-in table.)
CREATE TABLE IF NOT EXISTS session_keys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    key_hash TEXT NOT NULL UNIQUE,
    -- JSON array of repos.id: the only repositories this key may attach for
    repo_ids TEXT NOT NULL DEFAULT '[]',
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at TIMESTAMP,
    revoked_at TIMESTAMP
);

CREATE TABLE IF NOT EXISTS ci_sessions (
    backend_id INTEGER PRIMARY KEY REFERENCES backends(id) ON DELETE CASCADE,
    -- the client's own random id: a reconnect resumes the same row
    client_id TEXT NOT NULL UNIQUE,
    key_id INTEGER NOT NULL REFERENCES session_keys(id) ON DELETE CASCADE,
    repo_id INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    branch TEXT NOT NULL,
    host TEXT NOT NULL DEFAULT '',
    version TEXT NOT NULL DEFAULT '',
    attached_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at TIMESTAMP NOT NULL,
    ended_at TIMESTAMP
);

-- per-repo switch: may this repo's pull request jobs run in a session?
ALTER TABLE repos ADD COLUMN allow_sessions INTEGER NOT NULL DEFAULT 0;

-- the commit a job tests, so a session can ask about its own push
ALTER TABLE jobs ADD COLUMN head_sha TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_jobs_head_sha ON jobs(repo_id, head_sha);

INSERT
OR IGNORE INTO migrations (migration_number, migration_name)
VALUES
    (006, '006-ci-sessions');
