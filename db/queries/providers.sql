-- providers (external drop-in GitHub Actions runners)

-- name: ListProviders :many
SELECT * FROM providers ORDER BY priority, id;

-- name: GetProvider :one
SELECT * FROM providers WHERE id = ?;

-- name: GetProviderBySlug :one
SELECT * FROM providers WHERE slug = ?;

-- name: CountProviders :one
SELECT COUNT(*) FROM providers;

-- name: InsertProvider :execresult
INSERT INTO providers (
    slug, name, enabled, labels_json, monthly_minute_cap, monthly_start_cap,
    daily_start_cap, concurrency_limit, priority, weight, preset
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateProvider :exec
UPDATE providers SET
    name = ?, enabled = ?, labels_json = ?, monthly_minute_cap = ?,
    monthly_start_cap = ?, daily_start_cap = ?, concurrency_limit = ?,
    priority = ?, weight = ?, updated_at = CURRENT_TIMESTAMP
WHERE id = ?;

-- name: SetProviderEnabled :exec
UPDATE providers SET enabled = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: DeleteProvider :exec
DELETE FROM providers WHERE id = ? AND preset = 0;

-- name: ResetProviderUsage :exec
UPDATE providers SET
    usage_month = ?, usage_minutes = 0, usage_starts = 0,
    usage_day = ?, usage_day_starts = 0, updated_at = CURRENT_TIMESTAMP
WHERE id = ?;

-- name: AddProviderUsage :exec
UPDATE providers SET
    usage_month = ?, usage_minutes = usage_minutes + ?,
    usage_starts = usage_starts + ?,
    usage_day = ?, usage_day_starts = usage_day_starts + ?,
    updated_at = CURRENT_TIMESTAMP
WHERE id = ?;

-- name: SetProviderDay :exec
UPDATE providers SET usage_day = ?, usage_day_starts = 0, updated_at = CURRENT_TIMESTAMP
WHERE id = ?;

-- relays

-- name: UpsertRelay :exec
INSERT INTO relays (github_job_id, run_id, repo_id, os, arch, cpus, target_kind, target_id, runner_label)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(github_job_id) DO UPDATE SET
    target_kind = excluded.target_kind, target_id = excluded.target_id,
    runner_label = excluded.runner_label, answered_at = CURRENT_TIMESTAMP;

-- name: GetRelay :one
SELECT * FROM relays WHERE github_job_id = ?;

-- name: GetRelayByLabel :one
SELECT * FROM relays WHERE runner_label = ?;

-- name: GetRelayByRun :one
SELECT * FROM relays WHERE run_id = ? ORDER BY answered_at DESC LIMIT 1;

-- name: ListRelays :many
SELECT * FROM relays;

-- name: SetRelayDownstream :exec
UPDATE relays SET downstream_job_id = ? WHERE github_job_id = ?;

-- name: CountOpenRelaysForProvider :one
SELECT COUNT(*) FROM relays
WHERE target_kind = 'provider' AND target_id = ? AND downstream_job_id IS NULL;

-- router state

-- name: GetRouterState :one
SELECT value FROM router_state WHERE key = ?;

-- name: SetRouterState :exec
INSERT INTO router_state (key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value;

-- jobs extras

-- name: SetJobProvider :exec
UPDATE jobs SET provider_id = ?, runner_label = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: SetJobRunnerLabel :exec
UPDATE jobs SET runner_label = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: CountLiveProviderJobs :one
SELECT COUNT(*) FROM jobs
WHERE provider_id = ? AND state IN ('queued', 'waiting', 'routed', 'provisioning', 'runner_online', 'running');
