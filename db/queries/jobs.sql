-- profiles (machine shapes selected by runs-on: tiny-ci-<profile>)

-- name: GetProfile :one
SELECT * FROM profiles WHERE name = ?;

-- name: ListProfiles :many
SELECT * FROM profiles ORDER BY name;

-- name: UpsertProfile :execresult
INSERT INTO profiles (name, description, arch, cpu, memory_mb, disk_gb, max_job_minutes, image)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET
    description = excluded.description, arch = excluded.arch, cpu = excluded.cpu,
    memory_mb = excluded.memory_mb, disk_gb = excluded.disk_gb,
    max_job_minutes = excluded.max_job_minutes, image = excluded.image;

-- name: MarkProfileBuilt :exec
UPDATE profiles SET runner_version = ?, built_at = ? WHERE name = ?;

-- name: DeleteProfile :exec
DELETE FROM profiles WHERE name = ?;

-- jobs (one row per GitHub workflow job)

-- name: InsertJob :execresult
INSERT INTO jobs (github_job_id, repo_id, full_name, run_id, run_attempt, job_name, html_url, labels, profile, queued_at, head_sha)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(github_job_id) DO UPDATE SET
    updated_at = CURRENT_TIMESTAMP;

-- name: GetJob :one
SELECT * FROM jobs WHERE id = ?;

-- name: GetJobByGithubID :one
SELECT * FROM jobs WHERE github_job_id = ?;

-- name: JobByGithubID :many
SELECT * FROM jobs WHERE github_job_id = ?;

-- name: ListJobs :many
SELECT * FROM jobs ORDER BY id DESC LIMIT ?;

-- name: ListJobsBySHA :many
SELECT * FROM jobs WHERE repo_id = ? AND head_sha = ? ORDER BY id;

-- name: ListJobsByState :many
SELECT * FROM jobs WHERE state IN (sqlc.slice('states')) ORDER BY id;

-- name: ListJobsInStates :many
SELECT * FROM jobs WHERE state IN (sqlc.slice('states')) ORDER BY id DESC LIMIT ?;

-- The job ledger (srv/ledger.go) is the only writer of jobs.state. A
-- transition is a compare-and-set on the state the caller saw: a job that
-- moved on meanwhile (completed, requeued) is never pulled back.
-- name: TransitionJob :execrows
UPDATE jobs SET state = sqlc.arg(to_state), note = sqlc.arg(note), updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from_state);

-- name: SetJobRoute :exec
UPDATE jobs SET backend_id = ?, route_id = ?, waiting_since = NULL WHERE id = ?;

-- name: SetJobWaitingSince :exec
UPDATE jobs SET waiting_since = COALESCE(waiting_since, ?) WHERE id = ?;

-- name: SetJobProvisioned :exec
UPDATE jobs SET instance_id = ?, runner_name = ?, runner_id = ?, provisioned_at = ? WHERE id = ?;

-- SetJobInstance moves a VM's bookkeeping onto the job its runner really
-- took (scheduler.adoptRunner): GitHub hands a JIT runner any queued job
-- with its labels, not the one it was minted for.
-- name: SetJobInstance :exec
UPDATE jobs SET instance_id = ?, backend_id = ?, runner_name = ?, runner_id = ?, provisioned_at = ? WHERE id = ?;

-- name: ClearJobInstance :exec
UPDATE jobs SET instance_id = NULL, runner_name = '', runner_id = NULL, provisioned_at = NULL WHERE id = ?;

-- name: SetJobRunner :exec
UPDATE jobs SET runner_name = ?, started_at = ? WHERE id = ?;

-- name: SetJobRunContext :exec
UPDATE jobs SET head_branch = ?, event = ?, fork_full_name = ? WHERE id = ?;

-- name: SetJobCacheMode :exec
UPDATE jobs SET cache_mode = ? WHERE id = ?;

-- name: SetJobConclusion :exec
UPDATE jobs SET conclusion = ?, finished_at = ? WHERE id = ?;

-- name: SetJobCacheResult :exec
UPDATE jobs SET cache_hit = ? WHERE id = ?;

-- name: SetJobCleaned :exec
UPDATE jobs SET cleaned_at = ? WHERE id = ?;

-- name: SetJobAttempts :exec
UPDATE jobs SET attempts = ? WHERE id = ?;

-- name: CountActiveJobsByRepo :one
SELECT COUNT(*) AS n FROM jobs
WHERE repo_id = ? AND state IN ('waiting','routed','provisioning','runner_online','running');

-- name: CountActiveJobs :one
SELECT COUNT(*) AS n FROM jobs
WHERE state IN ('waiting','routed','provisioning','runner_online','running');

-- name: JobStats :one
SELECT
    COUNT(*) FILTER (WHERE state IN ('waiting','routed','provisioning')) AS queued,
    COUNT(*) FILTER (WHERE state IN ('runner_online','running')) AS active,
    COUNT(*) FILTER (WHERE state IN ('completed','cleaned') AND conclusion = 'success') AS succeeded,
    COUNT(*) FILTER (WHERE state IN ('completed','cleaned') AND conclusion NOT IN ('success','')) AS failed
FROM jobs;

-- instances (one row per VM created by a backend)

-- name: InsertInstance :execresult
INSERT INTO instances (backend_id, external_id, job_id, state) VALUES (?, ?, ?, 'provisioning');

-- name: GetInstance :one
SELECT * FROM instances WHERE id = ?;

-- name: GetInstanceByJob :one
SELECT * FROM instances WHERE job_id = ? AND state != 'destroyed' LIMIT 1;

-- name: GetInstanceByExternal :one
SELECT * FROM instances WHERE backend_id = ? AND external_id = ? AND state != 'destroyed' LIMIT 1;

-- name: ListInstances :many
SELECT * FROM instances WHERE state != 'destroyed' ORDER BY id;

-- name: ListLiveInstancesByBackend :many
SELECT * FROM instances WHERE backend_id = ? AND state != 'destroyed';

-- name: SetInstanceRunning :execrows
UPDATE instances SET state = 'running', external_id = ? WHERE id = ? AND state = 'provisioning';

-- name: SetInstanceExternalID :exec
UPDATE instances SET external_id = ? WHERE id = ?;

-- name: SetInstanceJob :exec
UPDATE instances SET job_id = ? WHERE id = ?;

-- ReleaseInstance leaves a VM unowned, only while it still belongs to the
-- given job (an adoption that came first wins).
-- name: ReleaseInstance :execrows
UPDATE instances SET job_id = NULL WHERE id = ? AND job_id = ?;

-- name: SetInstanceRunner :exec
UPDATE instances SET runner_name = ? WHERE id = ?;

-- name: SetInstanceExit :exec
UPDATE instances SET exit_code = ? WHERE id = ?;

-- name: MarkInstanceDestroyed :exec
UPDATE instances SET state = 'destroyed', destroyed_at = ? WHERE id = ?;

-- job events (timeline)

-- name: InsertJobEvent :exec
INSERT INTO job_events (job_id, state, note) VALUES (?, ?, ?);

-- name: ListJobEvents :many
SELECT * FROM job_events WHERE job_id = ? ORDER BY id;
