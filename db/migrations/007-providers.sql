-- External drop-in GitHub Actions providers, relay decisions, and
-- round-robin / quota routing (docs/relay.md).

-- Hosted providers that take a job by their own runs-on label. tiny-ci
-- never talks to them: the relay job returns the label and the provider's
-- GitHub App runs the job. Presets are seeded disabled.
CREATE TABLE IF NOT EXISTS providers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL UNIQUE,
    enabled INTEGER NOT NULL DEFAULT 0,
    -- OS/arch/size → runs-on label, JSON object:
    -- {"linux/x64/2":"groundbox-2vcpu","linux/arm64/2":"groundbox-arm64-2vcpu"}
    labels_json TEXT NOT NULL DEFAULT '{}',
    -- monthly included minutes (0 = uncapped) and optional start caps
    monthly_minute_cap INTEGER NOT NULL DEFAULT 0,
    monthly_start_cap INTEGER NOT NULL DEFAULT 0,
    daily_start_cap INTEGER NOT NULL DEFAULT 0,
    concurrency_limit INTEGER NOT NULL DEFAULT 0,
    -- lower priority is tried first in ordered routing; weight is unused
    -- spare for later weighted round-robin
    priority INTEGER NOT NULL DEFAULT 100,
    weight INTEGER NOT NULL DEFAULT 1,
    -- usage this UTC month / day; reset when the period rolls
    usage_month TEXT NOT NULL DEFAULT '',
    usage_minutes INTEGER NOT NULL DEFAULT 0,
    usage_starts INTEGER NOT NULL DEFAULT 0,
    usage_day TEXT NOT NULL DEFAULT '',
    usage_day_starts INTEGER NOT NULL DEFAULT 0,
    preset INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- One answered relay job: which target it picked and the label it returned.
CREATE TABLE IF NOT EXISTS relays (
    github_job_id INTEGER PRIMARY KEY,
    run_id INTEGER NOT NULL,
    repo_id INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    os TEXT NOT NULL DEFAULT 'linux',
    arch TEXT NOT NULL DEFAULT 'x64',
    cpus INTEGER NOT NULL DEFAULT 2,
    -- 'backend' | 'provider'
    target_kind TEXT NOT NULL,
    target_id INTEGER NOT NULL,
    runner_label TEXT NOT NULL,
    downstream_job_id INTEGER,
    answered_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_relays_run ON relays(run_id);
CREATE INDEX IF NOT EXISTS idx_relays_label ON relays(runner_label);

-- Round-robin cursor and other small router keys.
CREATE TABLE IF NOT EXISTS router_state (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- ordered (default, existing behaviour) | round_robin
ALTER TABLE routes ADD COLUMN strategy TEXT NOT NULL DEFAULT 'ordered';
-- provider ids this rule may use, JSON array; '[]' = every enabled provider
ALTER TABLE routes ADD COLUMN providers_json TEXT NOT NULL DEFAULT '[]';

-- Where a job ran when it was not a local host (provider name shown as host).
ALTER TABLE jobs ADD COLUMN provider_id INTEGER;
ALTER TABLE jobs ADD COLUMN runner_label TEXT NOT NULL DEFAULT '';

INSERT
OR IGNORE INTO migrations (migration_number, migration_name)
VALUES
    (007, '007-providers');
