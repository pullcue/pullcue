// Package assets holds PullCue's logos and icons. FS embeds the few of them
// that the setup pages serve, so that this folder stays their one source.
package assets

import "embed"

// FS holds the icons the setup pages serve, at their paths in this folder.
//
//go:embed icon.png icon.svg favicons/favicon.svg favicons/favicon-32x32.png
var FS embed.FS
