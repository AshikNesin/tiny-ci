-- PRD 7: GitHub hands a job to any runner whose labels it asks for, and a
-- fork PR's author writes its runs-on, so no runner label can keep a fork
-- PR job off a Mac runner started for a trusted job in the same repo.
-- fork_seen_at records when tiny-ci first saw a fork PR job in a repo;
-- from then on, unless the repo's fork policy is "allow", none of its jobs
-- are placed on a Mac (srv/trust.go forkLocked).
ALTER TABLE repos ADD COLUMN fork_seen_at TIMESTAMP;

