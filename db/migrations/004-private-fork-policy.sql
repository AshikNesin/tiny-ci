-- PRD 7: fork PRs are refused by default in private repositories. Repos
-- were inserted with the column default ('sandbox') whatever their
-- visibility, while the dashboard said private repos default to refuse.
-- Bring private repos still on the old default in line with what the
-- dashboard showed.
UPDATE repos SET fork_policy = 'refuse' WHERE visibility = 'private' AND fork_policy = 'sandbox';
