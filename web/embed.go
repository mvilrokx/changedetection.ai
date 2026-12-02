// Package web holds the UI's static files, embedded so the binary needs nothing beside it.
package web

import "embed"

// Static holds static/: the stylesheet, the pinned Datastar client and the Inter font.
//
//go:embed static
var Static embed.FS
