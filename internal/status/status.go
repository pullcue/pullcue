// Package status serves Pull Cue's health check. The status page is not
// built yet.
package status

import "net/http"

// Healthz answers the health check with 200 while Pull Cue is serving.
func Healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}
