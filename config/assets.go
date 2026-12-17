// Package configassets embeds the publishable configuration examples.
package configassets

import "embed"

// Examples contains the files `mio init` seeds into a configuration directory.
//
//go:embed base.yaml providers.yaml mio.yaml
var Examples embed.FS
