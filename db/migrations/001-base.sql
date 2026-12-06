-- Base schema: config, auth, the GitHub App, installations, repositories,
-- backends (exe.dev connection and Mac agents), routing rules and caches.
-- Jobs/instances/profiles live in 002-jobs.sql.

CREATE TABLE IF NOT EXISTS migrations (
    migration_number INTEGER PRIMARY KEY,
    migration_name TEXT NOT NULL,
    executed_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Small key/value store: admin password hash, misc settings.
CREATE TABLE IF NOT EXISTS config (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Dashboard sessions (cookie value stored hashed).
CREATE TABLE IF NOT EXISTS sessions (
    token_hash TEXT PRIMARY KEY,
    created_at TIMESTAMP NOT NULL,
    expires_at TIMESTAMP NOT NULL
);

-- The GitHub App created through the manifest flow (github_app.go).
-- One row (id = 1) once connected. private_key is sealed (secrets.go).
CREATE TABLE IF NOT EXISTS github_app (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    app_id INTEGER NOT NULL,
    slug TEXT NOT NULL,
    client_id TEXT NOT NULL DEFAULT '',
    client_secret TEXT NOT NULL DEFAULT '',
    private_key TEXT NOT NULL,
    webhook_secret TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Manifest/install flows: state travels through GitHub, binding through a
-- browser cookie; both stored hashed and single use (github_app.go).
CREATE TABLE IF NOT EXISTS github_flows (
    state TEXT PRIMARY KEY,
    binding TEXT NOT NULL,
    kind TEXT NOT NULL,
    expires_at TIMESTAMP NOT NULL
);

-- Where the App is installed. installation id is GitHub's numeric id.
CREATE TABLE IF NOT EXISTS installations (
    id INTEGER PRIMARY KEY,
    account_login TEXT NOT NULL,
    account_type TEXT NOT NULL DEFAULT 'User',
    removed_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Repositories the App is installed on, with per-repo trust settings (PRD §7).
CREATE TABLE IF NOT EXISTS repos (
    id INTEGER PRIMARY KEY,
    installation_id INTEGER NOT NULL REFERENCES installations(id) ON DELETE CASCADE,
    full_name TEXT NOT NULL UNIQUE,
    owner TEXT NOT NULL,
    name TEXT NOT NULL,
    -- 'public' | 'private' (re-read on every route decision, PRD §7)
    visibility TEXT NOT NULL DEFAULT 'private',
    -- fork pull request policy: 'sandbox' | 'refuse' | 'allow' (PRD §7)
    fork_policy TEXT NOT NULL DEFAULT 'sandbox',
    -- explicit per-repo switch to let a public repo run on a Mac backend
    allow_host INTEGER NOT NULL DEFAULT 0,
    -- branches whose jobs may write the repo cache, JSON array; '' = default
    -- branch only
    cache_write_branches TEXT NOT NULL DEFAULT '',
    -- repo-allowed profiles, JSON array; '' = all
    allowed_profiles TEXT NOT NULL DEFAULT '',
    -- per-repo concurrency limit (0 = no extra limit beyond backends)
    concurrency_limit INTEGER NOT NULL DEFAULT 0,
    default_branch TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Backends: kind 'exedev' (HTTPS API) or 'agent' (Mac mini via agent_hub).
CREATE TABLE IF NOT EXISTS backends (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL,
    name TEXT NOT NULL UNIQUE,
    enabled INTEGER NOT NULL DEFAULT 1,
    slots INTEGER NOT NULL DEFAULT 2,
    -- 'arm64' | 'amd64' | 'either' (PRD §5 architecture limits)
    arch TEXT NOT NULL DEFAULT 'either',
    -- exe.dev only: monthly spend cap in cents (0 = uncapped) and a running
    -- total for the month (YYYY-MM), counted from billed VM-seconds
    spend_cap_cents INTEGER NOT NULL DEFAULT 0,
    spend_month TEXT NOT NULL DEFAULT '',
    spend_cents INTEGER NOT NULL DEFAULT 0,
    -- exedev API token, sealed (secrets.go); agent backends keep no secret
    sealed_token TEXT,
    -- health tracking for routing (router.go): 'ok' | 'degraded' | 'offline'
    health_state TEXT NOT NULL DEFAULT 'ok',
    health_note TEXT NOT NULL DEFAULT '',
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Mac agents connected to an agent backend (agent_hub.go). The join code is
-- exchanged once for the token stored here (hashed).
CREATE TABLE IF NOT EXISTS agents (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    backend_id INTEGER NOT NULL REFERENCES backends(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    slots INTEGER NOT NULL DEFAULT 2,
    version TEXT NOT NULL DEFAULT '',
    -- 'ok' | 'missing' | 'broken': the VM tool's status from `hello`
    vm_tool TEXT NOT NULL DEFAULT 'unknown',
    online INTEGER NOT NULL DEFAULT 0,
    last_seen_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Single-use codes for `tiny-ci agent join <code>` (agent/join.go).
CREATE TABLE IF NOT EXISTS join_codes (
    code_hash TEXT PRIMARY KEY,
    backend_id INTEGER NOT NULL REFERENCES backends(id) ON DELETE CASCADE,
    expires_at TIMESTAMP NOT NULL,
    used_at TIMESTAMP
);

-- Ordered routing rules (router.go): first match wins.
CREATE TABLE IF NOT EXISTS routes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    position INTEGER NOT NULL,
    -- match: exact 'owner/name', glob 'owner/*', or '' (any repo)
    match_repo TEXT NOT NULL DEFAULT '',
    -- 'public' | 'private' | '' (any)
    match_visibility TEXT NOT NULL DEFAULT '',
    -- profile name, or '' (any profile)
    match_profile TEXT NOT NULL DEFAULT '',
    -- ordered backend ids with per-rule limits, JSON:
    -- [{"backend_id":2,"slots":1},{"backend_id":1}]
    backends_json TEXT NOT NULL DEFAULT '[]',
    -- how long a job waits for a busy preferred backend before overflow
    -- to the next one (PRD §5); 0 = overflow immediately
    overflow_wait_seconds INTEGER NOT NULL DEFAULT 60,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Per-repo cache state per backend (cache.go). Location is backend-specific
-- (host directory, object key).
CREATE TABLE IF NOT EXISTS caches (
    repo_id INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    backend_id INTEGER NOT NULL REFERENCES backends(id) ON DELETE CASCADE,
    location TEXT NOT NULL DEFAULT '',
    size_bytes INTEGER NOT NULL DEFAULT 0,
    hits INTEGER NOT NULL DEFAULT 0,
    misses INTEGER NOT NULL DEFAULT 0,
    last_write_at TIMESTAMP,
    last_use_at TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (repo_id, backend_id)
);

-- Webhook delivery UUIDs for dedupe (github_webhook.go).
CREATE TABLE IF NOT EXISTS deliveries (
    id TEXT PRIMARY KEY,
    received_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Audit log of settings changes (SEC-4).
CREATE TABLE IF NOT EXISTS audit_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT ''
);

INSERT
OR IGNORE INTO migrations (migration_number, migration_name)
VALUES
    (001, '001-base');
