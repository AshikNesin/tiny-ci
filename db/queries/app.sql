-- config

-- name: GetConfig :one
SELECT value FROM config WHERE key = ?;

-- name: SetConfig :exec
INSERT INTO config (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;

-- Sets a config value only if it is unset or empty: first-run setup
-- claims the admin password atomically, so of two racing requests exactly
-- one wins (0 rows = someone else did).
-- name: ClaimConfig :execrows
INSERT INTO config (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
WHERE config.value = '';

-- sessions

-- name: CreateSession :exec
INSERT INTO sessions (token_hash, created_at, expires_at) VALUES (?, ?, ?);

-- name: SessionByHash :one
SELECT * FROM sessions WHERE token_hash = ? AND expires_at > ?;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE token_hash = ?;

-- name: DeleteOtherSessions :exec
DELETE FROM sessions WHERE token_hash != ?;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at <= ?;

-- github app (single row)

-- name: GetGithubApp :one
SELECT * FROM github_app WHERE id = 1;

-- Insert-only: a connected app is replaced only by disconnecting first,
-- so two racing manifest callbacks cannot overwrite each other's key.
-- name: InsertGithubApp :execrows
INSERT INTO github_app (id, app_id, slug, client_id, client_secret, private_key, webhook_secret)
VALUES (1, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO NOTHING;

-- name: DeleteGithubApp :exec
DELETE FROM github_app;

-- manifest/install flows (single use, hashed state+binding)

-- name: CreateGithubFlow :exec
INSERT INTO github_flows (state, binding, kind, expires_at) VALUES (?, ?, ?, ?);

-- name: ClaimGithubFlow :execrows
DELETE FROM github_flows WHERE state = ? AND binding = ? AND kind = ? AND expires_at > ?;

-- name: DeleteExpiredGithubFlows :exec
DELETE FROM github_flows WHERE expires_at <= ?;

-- name: DeleteGithubFlows :exec
DELETE FROM github_flows;

-- installations

-- name: UpsertInstallation :execresult
INSERT INTO installations (id, account_login, account_type) VALUES (?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    account_login = excluded.account_login, account_type = excluded.account_type,
    removed_at = NULL;

-- name: MarkInstallationRemoved :exec
UPDATE installations SET removed_at = ? WHERE id = ?;

-- name: ListInstallations :many
SELECT * FROM installations ORDER BY id;

-- repositories

-- fork_policy is set on first insert only (its default depends on the
-- visibility, PRD 7); after that it is the admin's setting.
-- name: UpsertRepo :execresult
INSERT INTO repos (id, installation_id, full_name, owner, name, visibility, default_branch, fork_policy)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    installation_id = excluded.installation_id, full_name = excluded.full_name,
    owner = excluded.owner, name = excluded.name, visibility = excluded.visibility,
    default_branch = excluded.default_branch, updated_at = CURRENT_TIMESTAMP;

-- name: SetRepoVisibility :exec
UPDATE repos SET visibility = ?, updated_at = CURRENT_TIMESTAMP
WHERE full_name = ? AND visibility != ?;

-- name: SetRepoName :exec
UPDATE repos SET full_name = ?, owner = ?, name = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: SetRepoDefaultBranch :exec
UPDATE repos SET default_branch = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: UpdateRepoSettings :exec
UPDATE repos SET
    fork_policy = ?, allow_host = ?, allow_sshgift = ?, cache_write_branches = ?,
    allowed_profiles = ?, concurrency_limit = ?, allow_sessions = ?,
    updated_at = CURRENT_TIMESTAMP
WHERE id = ?;

-- MarkRepoForkSeen stamps the first fork PR job seen in a repo; rows is 1
-- only the first time.
-- name: MarkRepoForkSeen :execrows
UPDATE repos SET fork_seen_at = ? WHERE id = ? AND fork_seen_at IS NULL;

-- name: GetRepo :one
SELECT * FROM repos WHERE id = ?;

-- name: GetRepoByFullName :one
SELECT * FROM repos WHERE full_name = ?;

-- name: ListRepos :many
SELECT * FROM repos ORDER BY full_name;

-- name: DeleteRepo :exec
DELETE FROM repos WHERE id = ?;

-- name: DeleteReposNotIn :exec
DELETE FROM repos WHERE installation_id = ? AND full_name NOT IN (sqlc.slice('names'));

-- backends

-- name: CreateBackend :execresult
INSERT INTO backends (kind, name, slots, arch, spend_cap_cents, sealed_token, updated_at)
VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP);

-- name: GetBackend :one
SELECT * FROM backends WHERE id = ?;

-- name: GetBackendByName :one
SELECT * FROM backends WHERE name = ?;

-- Every backend that can take a job: ended sessions keep their row (old
-- jobs name it) but are disabled for good, and left out here.
-- name: ListBackends :many
SELECT * FROM backends WHERE NOT (kind = 'session' AND enabled = 0) ORDER BY id;

-- name: ListBackendNames :many
SELECT id, name FROM backends;

-- name: SetBackendEnabled :exec
UPDATE backends SET enabled = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: UpdateBackend :exec
UPDATE backends SET
    name = ?, enabled = ?, slots = ?, arch = ?, spend_cap_cents = ?,
    updated_at = CURRENT_TIMESTAMP
WHERE id = ?;

-- name: SetBackendToken :exec
UPDATE backends SET sealed_token = ? WHERE id = ?;

-- name: SetBackendHealth :exec
UPDATE backends SET health_state = ?, health_note = ?, consecutive_failures = ? WHERE id = ?;

-- name: AddBackendSpend :exec
UPDATE backends SET
    spend_month = ?,
    spend_cents = CASE WHEN spend_month = ? THEN spend_cents + ? ELSE ? END
WHERE id = ?;

-- name: DeleteBackend :exec
DELETE FROM backends WHERE id = ?;

-- agents

-- name: CreateAgent :execresult
INSERT INTO agents (backend_id, name, token_hash) VALUES (?, ?, ?);

-- name: GetAgentByToken :one
SELECT * FROM agents WHERE token_hash = ?;

-- name: ListAgents :many
SELECT * FROM agents ORDER BY backend_id, name;

-- name: AgentHello :exec
UPDATE agents SET slots = ?, version = ?, vm_tool = ?, online = 1, last_seen_at = ? WHERE id = ?;

-- name: TouchAgent :exec
UPDATE agents SET online = 1, last_seen_at = ? WHERE id = ?;

-- name: SetAgentOnline :exec
UPDATE agents SET online = ?, last_seen_at = ? WHERE id = ?;

-- name: MarkStaleAgentsOffline :exec
UPDATE agents SET online = 0 WHERE last_seen_at IS NOT NULL AND last_seen_at < ?;

-- name: DeleteAgent :exec
DELETE FROM agents WHERE id = ?;

-- session keys and CI sessions (srv/sessions.go)

-- name: CreateSessionKey :execresult
INSERT INTO session_keys (name, key_hash, repo_ids) VALUES (?, ?, ?);

-- name: GetSessionKeyByHash :one
SELECT * FROM session_keys WHERE key_hash = ? AND revoked_at IS NULL;

-- name: ListSessionKeys :many
SELECT * FROM session_keys WHERE revoked_at IS NULL ORDER BY id;

-- name: TouchSessionKey :exec
UPDATE session_keys SET last_used_at = ? WHERE id = ?;

-- name: RevokeSessionKey :execrows
UPDATE session_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL;

-- name: CreateCISession :exec
INSERT INTO ci_sessions (backend_id, client_id, key_id, repo_id, branch, host, version, last_seen_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetCISessionByClient :one
SELECT * FROM ci_sessions WHERE client_id = ?;

-- name: GetCISession :one
SELECT * FROM ci_sessions WHERE backend_id = ?;

-- name: ListLiveCISessions :many
SELECT * FROM ci_sessions WHERE ended_at IS NULL ORDER BY backend_id;

-- name: ResumeCISession :exec
UPDATE ci_sessions SET ended_at = NULL, version = ?, last_seen_at = ? WHERE backend_id = ?;

-- name: TouchCISession :exec
UPDATE ci_sessions SET last_seen_at = ? WHERE backend_id = ?;

-- name: EndCISession :execrows
UPDATE ci_sessions SET ended_at = ? WHERE backend_id = ? AND ended_at IS NULL;

-- Ended sessions that still have a live VM row: a job whose VM came up
-- while its session was ending.
-- name: ListEndedSessionsWithInstances :many
SELECT DISTINCT s.backend_id FROM ci_sessions s
JOIN instances i ON i.backend_id = s.backend_id
WHERE s.ended_at IS NOT NULL AND i.state != 'destroyed';

-- join codes

-- name: CreateJoinCode :exec
INSERT INTO join_codes (code_hash, backend_id, expires_at) VALUES (?, ?, ?);

-- name: ClaimJoinCode :one
UPDATE join_codes SET used_at = ?
WHERE code_hash = ? AND used_at IS NULL AND expires_at > ?
RETURNING backend_id;

-- name: DeleteExpiredJoinCodes :exec
DELETE FROM join_codes WHERE expires_at <= ?;

-- routes (ordered; first match wins)

-- name: CreateRoute :execresult
INSERT INTO routes (position, match_repo, match_visibility, match_profile, backends_json, overflow_wait_seconds, strategy, providers_json)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListRoutes :many
SELECT * FROM routes ORDER BY position;

-- name: GetRoute :one
SELECT * FROM routes WHERE id = ?;

-- name: UpdateRoute :exec
UPDATE routes SET
    match_repo = ?, match_visibility = ?, match_profile = ?,
    backends_json = ?, overflow_wait_seconds = ?,
    strategy = ?, providers_json = ?
WHERE id = ?;

-- name: SetRoutePosition :exec
UPDATE routes SET position = ? WHERE id = ?;

-- name: DeleteRoute :exec
DELETE FROM routes WHERE id = ?;

-- caches (per repo per backend)

-- name: GetCache :one
SELECT * FROM caches WHERE repo_id = ? AND backend_id = ?;

-- name: ListCaches :many
SELECT c.*, r.full_name FROM caches c JOIN repos r ON r.id = c.repo_id ORDER BY r.full_name;

-- name: CreateCacheIfMissing :exec
INSERT INTO caches (repo_id, backend_id, location) VALUES (?, ?, ?)
ON CONFLICT(repo_id, backend_id) DO NOTHING;

-- name: TouchCacheUse :exec
UPDATE caches SET hits = hits + ?, misses = misses + 1 - ?, last_use_at = ?,
    updated_at = CURRENT_TIMESTAMP
WHERE repo_id = ? AND backend_id = ?;

-- name: SetCacheWrite :exec
UPDATE caches SET location = ?, size_bytes = ?, last_write_at = ?, updated_at = CURRENT_TIMESTAMP
WHERE repo_id = ? AND backend_id = ?;

-- name: DeleteCache :exec
DELETE FROM caches WHERE repo_id = ? AND backend_id = ?;

-- webhook delivery dedupe

-- name: InsertDelivery :execrows
INSERT OR IGNORE INTO deliveries (id) VALUES (?);

-- name: DeliverySeen :one
SELECT COUNT(*) FROM deliveries WHERE id = ?;

-- name: DeleteDelivery :exec
DELETE FROM deliveries WHERE id = ?;

-- name: PurgeOldDeliveries :exec
DELETE FROM deliveries WHERE received_at < ?;

-- audit log

-- name: InsertAudit :exec
INSERT INTO audit_log (actor, action, detail) VALUES (?, ?, ?);

-- name: ListAudit :many
SELECT * FROM audit_log ORDER BY id DESC LIMIT 200;
