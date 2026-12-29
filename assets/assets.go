// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package assets holds PullCue's logos, icons and screenshots. FS embeds the
// few of them that the setup pages serve, so that this folder stays their
// one source.
package assets

import "embed"

// FS holds the icons and the screenshots the setup pages serve, at their paths
// in this folder.
//
// icon.png is icon.svg as an image of 1024 pixels, for the Slack App's icon.
// Slack takes a square one of 512 to 2000 pixels.
//
// github-icon.png is for uploading to GitHub as the GitHub App's logo.
// GitHub shows a logo small, inside a circle of the app's badge background
// colour, so this is the drawing of icon.svg cropped closer, with the viewBox
// "165 158 430 430", on an opaque square of the colour the owner is told to set.
//
//go:embed github-icon.png icon.png icon.svg favicons/favicon.svg favicons/favicon-32x32.png screenshots/slack-app-token.png screenshots/slack-bot-token.png
var FS embed.FS
