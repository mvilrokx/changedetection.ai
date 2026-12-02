package web

import (
	"net/http"

	assets "changedetection/web"
)

// staticFiles are the files pages load, each with its Content-Type. Anything else under static/, such as the version
// note or the font's licence, isn't served. Go's own table of types has no entry for woff2, so each type is set here.
var staticFiles = map[string]string{
	"app.css":                             "text/css; charset=utf-8",
	"datastar.js":                         "text/javascript; charset=utf-8",
	"fonts/inter-latin-wght-normal.woff2": "font/woff2",
}

func serveStatic(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")
	contentType, ok := staticFiles[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	http.ServeFileFS(w, r, assets.Static, "static/"+name)
}
