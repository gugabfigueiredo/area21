package nwc

import "embed"

// Source is the code of this package, for the images that need it.
//
//go:embed nwc.go
var Source embed.FS
