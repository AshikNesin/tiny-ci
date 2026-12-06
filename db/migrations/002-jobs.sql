-- Jobs, instances, profiles: the CI data (PRD §10 data model).

-- Machine shapes selected by `runs-on: tiny-ci-<profile>` (RUN-5).
CREATE TABLE IF NOT EXISTS profiles (
    name TEXT PRIMARY KEY,
    description TEXT NOT NULL DEFAULT '',
    -- 'arm64' | 'amd64' | 'either'
    arch TEXT NOT NULL DEFAULT 'either',
    cpu INTEGER NOT NULL DEFAULT 4,
    memory_mb INTEGER NOT NULL DEFAULT 8192,
    disk_gb INTEGER NOT NULL DEFAULT 20,
    -- hard ceiling for any job in this profile (reaper, PRD §6)
    max_job_minutes INTEGER NOT NULL DEFAULT 60,
    -- warm-image recipe (Dockerfile-ish text) and the runner version baked
    -- into the last build; built images are per backend
    image TEXT NOT NULL DEFAULT '',
    runner_version TEXT NOT NULL DEFAULT '',
    built_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- One row per GitHub workflow job tiny-ci has seen.
CREATE TABLE IF NOT EXISTS jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    github_job_id INTEGER NOT NULL UNIQUE,
    repo_id INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    full_name TEXT NOT NULL,
    run_id INTEGER NOT NULL,
    run_attempt INTEGER NOT NULL DEFAULT 1,
    job_name TEXT NOT NULL DEFAULT '',
    html_url TEXT NOT NULL DEFAULT '',
    -- labels as sent by GitHub, JSON array
    labels TEXT NOT NULL DEFAULT '[]',
    profile TEXT NOT NULL,
    -- queued | waiting | routed | provisioning | runner_online | running |
    -- completed | cleaned | refused | failed (scheduler.go state machine)
    state TEXT NOT NULL DEFAULT 'queued',
    -- human-readable reason while waiting/refused/failed
    note TEXT NOT NULL DEFAULT '',
    backend_id INTEGER REFERENCES backends(id) ON DELETE SET NULL,
    instance_id INTEGER,
    runner_name TEXT NOT NULL DEFAULT '',
    -- GitHub's runner registration id, for deleting leftover records
    runner_id INTEGER,
    conclusion TEXT NOT NULL DEFAULT '',
    -- read-write | read-only | none (cache trust, cache.go)
    cache_mode TEXT NOT NULL DEFAULT 'read-only',
    cache_hit INTEGER,
    head_branch TEXT NOT NULL DEFAULT '',
    -- workflow event, e.g. push | pull_request; set from the run
    event TEXT NOT NULL DEFAULT '',
    -- fork head repo full name when the run is a fork PR ('' otherwise)
    fork_full_name TEXT NOT NULL DEFAULT '',
    -- routing/provision attempts for backoff
    attempts INTEGER NOT NULL DEFAULT 0,
    -- the rule that placed this job (per-rule slot limits, PRD §5)
    route_id INTEGER,
    -- when the job first became waiting (overflow timers, PRD §5)
    waiting_since TIMESTAMP,
    queued_at TIMESTAMP,
    started_at TIMESTAMP,
    finished_at TIMESTAMP,
    provisioned_at TIMESTAMP,
    cleaned_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- One row per VM created by a backend (the link between jobs and VMs).
CREATE TABLE IF NOT EXISTS instances (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    backend_id INTEGER NOT NULL REFERENCES backends(id) ON DELETE CASCADE,
    -- backend's own identifier (exe.dev VM name, agent slot id)
    external_id TEXT NOT NULL DEFAULT '',
    job_id INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
    -- provisioning | running | destroyed
    state TEXT NOT NULL DEFAULT 'provisioning',
    runner_name TEXT NOT NULL DEFAULT '',
    exit_code INTEGER,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    destroyed_at TIMESTAMP
);

-- State-transition log for the job timeline (PRD §10: "All transitions are
-- rows in SQLite").
CREATE TABLE IF NOT EXISTS job_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    state TEXT NOT NULL,
    note TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_jobs_state ON jobs(state);
CREATE INDEX IF NOT EXISTS idx_jobs_repo ON jobs(repo_id);
CREATE INDEX IF NOT EXISTS idx_instances_job ON instances(job_id);

INSERT
OR IGNORE INTO migrations (migration_number, migration_name)
VALUES
    (002, '002-jobs');
