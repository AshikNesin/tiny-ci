-- Explicit per-repository opt-in for third-party ephemeral ssh.gift runners.
-- Default 0 (off): ssh.gift is a public third-party host, so only public
-- repositories explicitly opted in — with <=10m profiles and no secrets —
-- may ever be placed there.
ALTER TABLE repos ADD COLUMN allow_sshgift INTEGER NOT NULL DEFAULT 0;

INSERT
OR IGNORE INTO migrations (migration_number, migration_name)
VALUES
    (008, '008-repo-allow-sshgift');
