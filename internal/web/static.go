package web

import (
	"bytes"
	"net/http"
	"time"

	assets "changedetection/web"
)

func serveStatic(w http.ResponseWriter, r *http.Request) {
	a, ok := assets.Lookup(r.PathValue("path"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", a.ContentType)
	w.Header().Set("ETag", `"`+a.Version+`"`)
	// The pages ask for each file with its current version, and those bytes never change, so the browser may keep
	// them for good. Any other address is checked each time, which the ETag makes cheap.
	if r.URL.Query().Get("v") == a.Version {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(a.Body))
}
