// Package web embeds the built frontend (web/dist, produced by `make web`).
package web

import "embed"

// Dist holds dist/ as built; it contains only .gitkeep until `make web` runs.
//
//go:embed all:dist
var Dist embed.FS
