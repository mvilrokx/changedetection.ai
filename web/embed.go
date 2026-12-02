// Package web holds the UI's static files, embedded so the binary needs nothing beside it.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"strings"
)

// static holds static/: the stylesheet, the pinned Datastar client and the Inter font.
//
//go:embed static
var static embed.FS

// Asset is one file the pages load.
type Asset struct {
	Body        []byte
	ContentType string
	// Version is the start of the body's SHA-256, so it changes whenever the file does.
	Version string
}

// files are the files pages load, with their Content-Type. Anything else under static/, such as the version note or
// the font's licence, isn't served. Go's own table of types has no entry for woff2, so each type is set here. The
// stylesheet comes last, because it refers to the font by the font's version.
var files = []struct{ name, contentType string }{
	{"fonts/inter-latin-wght-normal.woff2", "font/woff2"},
	{"datastar.js", "text/javascript; charset=utf-8"},
	{"app.css", "text/css; charset=utf-8"},
}

var assets = load()

func load() map[string]Asset {
	loaded := make(map[string]Asset, len(files))
	for _, f := range files {
		body, err := static.ReadFile("static/" + f.name)
		if err != nil {
			panic(fmt.Sprintf("web: the embedded file %s is missing: %v", f.name, err))
		}
		if strings.HasPrefix(f.contentType, "text/css") {
			body = versionReferences(body, loaded)
		}
		sum := sha256.Sum256(body)
		loaded[f.name] = Asset{Body: body, ContentType: f.contentType, Version: hex.EncodeToString(sum[:])[:12]}
	}
	return loaded
}

// versionReferences gives each url("/static/…") in a stylesheet its file's version. Without it, the font keeps a plain
// URL. The browser checks that URL on every page, so the text paints before the font arrives.
func versionReferences(css []byte, loaded map[string]Asset) []byte {
	s := string(css)
	for name, a := range loaded {
		s = strings.ReplaceAll(s, `url("/static/`+name+`")`, `url("/static/`+name+"?v="+a.Version+`")`)
	}
	return []byte(s)
}

// Lookup returns the file at name, a path under static/, if it is one the pages load.
func Lookup(name string) (Asset, bool) {
	a, ok := assets[name]
	return a, ok
}

// URL returns the address of the file at name with its version. A browser may keep that address's content for good,
// because a changed file gets a new address.
func URL(name string) string {
	a, ok := assets[name]
	if !ok {
		panic("web: " + name + " isn't a file the pages load")
	}
	return "/static/" + name + "?v=" + a.Version
}
