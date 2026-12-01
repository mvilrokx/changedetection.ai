package web

import (
	"net/http"

	assets "changedetection/web"
)

// staticFiles are the files pages load. Anything else under static/, such as the version note, isn't served.
var staticFiles = map[string]bool{"app.css": true, "datastar.js": true}

func serveStatic(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if !staticFiles[name] {
		http.NotFound(w, r)
		return
	}
	http.ServeFileFS(w, r, assets.Static, "static/"+name)
}
