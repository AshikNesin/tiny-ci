package srv

// Repository intake: every path that learns about a repository (a
// workflow_job webhook, installation_repositories, the periodic resync,
// demo seeding) records it through upsertRepo, so visibility — a SEC-1
// input — and the fork policy default are decided in one place.

import (
	"context"
	"strings"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// normalizeRepo fills the owner and name from full_name when absent and
// settles the visibility: GitHub's "visibility" field when present, else
// its "private" flag, else private (the legacy default).
func normalizeRepo(r githubRepo) githubRepo {
	if owner, name, ok := strings.Cut(r.FullName, "/"); ok {
		if r.Owner == "" {
			r.Owner = owner
		}
		if r.Name == "" {
			r.Name = name
		}
	}
	r.Visibility = strings.ToLower(strings.TrimSpace(r.Visibility))
	if r.Visibility == "" {
		r.Visibility = "private"
		if r.Private != nil && !*r.Private {
			r.Visibility = "public"
		}
	}
	return r
}

// defaultForkPolicy is the fork PR policy a newly seen repository starts
// with (PRD §7): sandbox for public repos, refuse for private ones.
func defaultForkPolicy(visibility string) string {
	if visibility == "public" {
		return "sandbox"
	}
	return "refuse"
}

// upsertRepo records a repository under an installation. The fork policy
// default applies on first insert only; after that it is the admin's.
func upsertRepo(ctx context.Context, q *dbgen.Queries, installationID int64, r githubRepo) error {
	r = normalizeRepo(r)
	_, err := q.UpsertRepo(ctx, dbgen.UpsertRepoParams{
		ID: r.ID, InstallationID: installationID, FullName: r.FullName,
		Owner: r.Owner, Name: r.Name, Visibility: r.Visibility,
		DefaultBranch: r.DefaultBranch, ForkPolicy: defaultForkPolicy(r.Visibility),
	})
	return err
}
