// Package calibrefast holds the files the server needs at run time, the
// page templates and the browser assets, embedded so the binary runs from
// any directory. It lives at the repository root because go:embed can't
// reach outside a package's folder; the server itself is in server/.
package calibrefast

import "embed"

// FS has templates/*.html, static/dist/ (built by `go generate`),
// static/vendor/ and static/icons/, at those paths. The server reads them
// from disk instead with -assets-dir, for development.
//
//go:embed templates/*.html static/dist static/vendor static/icons
var FS embed.FS
