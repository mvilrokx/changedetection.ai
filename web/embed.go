// Package web holds the UI's static files, embedded so the binary needs nothing beside it.
package web

import "embed"

// Static holds static/: the stylesheet and the pinned Datastar client.
//
//go:embed static
var Static embed.FS
