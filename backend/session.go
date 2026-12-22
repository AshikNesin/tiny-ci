package backend

// The plain JSON a cloud session reads from the control plane
// (srv/sessions.go), shared with its command line (agent/session.go).

// SessionCheck answers GET /api/session/check.
type SessionCheck struct {
	Repo  string `json:"repo"`  // as GitHub spells it
	Image string `json:"image"` // the default profile's runner image
}

// SessionStatus answers GET /api/session/status.
type SessionStatus struct {
	Jobs []SessionJob `json:"jobs"`
}

// SessionJob is one job of the commit asked about.
type SessionJob struct {
	GithubJobID int64  `json:"githubJobId"`
	Name        string `json:"name"`
	State       string `json:"state"`
	Note        string `json:"note"`
	Conclusion  string `json:"conclusion"`
	Result      string `json:"result"` // passed | failed | pending
	Host        string `json:"host"`
	URL         string `json:"url"`
}
