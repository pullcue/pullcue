// Package assets holds PullCue's logos, icons and screenshots. FS embeds the
// few of them that the setup pages serve, so that this folder stays their
// one source.
package assets

import "embed"

// FS holds the icons and the screenshots the setup pages serve, at their paths
// in this folder.
//
// github-icon.png is for uploading to GitHub as the GitHub App's logo.
// GitHub shows a logo small, inside a circle of the app's badge background
// colour, so this is the drawing of icon.svg cropped closer, with the viewBox
// "165 158 430 430", on an opaque square of the colour the owner is told to set.
//
//go:embed github-icon.png icon.svg favicons/favicon.svg favicons/favicon-32x32.png screenshots/slack-app-token.png screenshots/slack-bot-token.png
var FS embed.FS
