package nostrwire

import "embed"

// Source is the code of this package, for the images that need it.
//
//go:embed event.go sign.go
var Source embed.FS
