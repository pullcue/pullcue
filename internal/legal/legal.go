// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package legal holds the line about copyright, warranty and licence that the
// setup pages, the status page and the App Home tab in Slack end with. The
// line is what the AGPL calls Appropriate Legal Notices, and COPYRIGHT says what
// a modified version has to keep of it.
package legal

import "html/template"

// The line's parts, in the order they are shown. Name links to Site and Licence
// to LicenceURL.
const (
	Name       = "PullCue"
	Site       = "https://pullcue.dev/"
	Copyright  = " © 2026 Nick Clifford. "
	Terms      = "Free to share and change under the "
	Licence    = "AGPL version 3"
	Warranty   = ", without warranty."
	LicenceURL = "https://github.com/pullcue/pullcue/blob/main/LICENSE"
)

// HTML is the line for a web page. Its links open in a new tab.
const HTML = template.HTML(`<a href="` + Site + `" target="_blank" rel="noopener">` + Name + `</a>` + Copyright + Terms +
	`<a href="` + LicenceURL + `" target="_blank" rel="noopener">` + Licence + `</a>` + Warranty)
