package srv

// Serves the React UI (web/dist, embedded at build time) for every path
// the route table does not claim: real files as-is, everything else
// index.html so client-side routes (/jobs, /settings/…) survive a reload.

import (
	"io/fs"
	"net/http"

	"github.com/ashiknesin/tiny-ci/groot/core/spa"
	"github.com/ashiknesin/tiny-ci/web"
)

const uiNotBuilt = `<!doctype html><meta charset="utf-8"><title>tiny-ci</title>
<body style="font:14px system-ui;margin:4rem auto;max-width:36rem;line-height:1.5">
<h1 style="font-size:18px">The UI is not built into this binary</h1>
<p>Run <code>make build</code> (builds <code>web/</code>, then the Go binary), or
<code>make dev</code> for the Vite dev server. The API and webhook endpoints work regardless.</p>`

// spaHandler serves the UI through groot/core/spa. It sets no CSP of its own:
// handler() sends tiny-ci's on every response.
func spaHandler(dist fs.FS) http.Handler {
	if dist == nil {
		dist = web.Dist()
	}
	return spa.Handler(dist, spa.Options{Name: "tiny-ci", NotBuiltHTML: uiNotBuilt})
}
