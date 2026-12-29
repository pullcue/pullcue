// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"strings"
	"unicode"

	"github.com/pullcue/pullcue/internal/chat"
)

// The most of a pull request's description a card shows, by size: all of it,
// which with the link after it is kept within what a card's body holds
// (Slack's holds 3,000 characters), or only its start, which is also kept to
// maxStartLines lines.
const (
	maxDescription = 2000
	maxStart       = 240
	maxStartLines  = 2
)

// size is how much room a character takes: one, or for those a chat platform
// may have to escape, as Slack does with "&amp;", as many as that takes.
func size(r rune) int {
	switch r {
	case '&', '<', '>':
		return 5
	}
	return 1
}

// fullDescription gives a description as a card's body: its lines, with a
// link to the pull request at url after them if they are cut at
// maxDescription, or if text is only the start of it, which cut says.
func fullDescription(text string, cut bool, url string) []chat.Line {
	return cutLines(paragraphs(text), maxDescription, cut, url)
}

// paragraphs gives a text's lines with one empty line between paragraphs,
// however many there were, and none at either end.
func paragraphs(text string) []string {
	var lines []string
	for _, l := range descriptionLines(text) {
		if l != "" || (len(lines) > 0 && lines[len(lines)-1] != "") {
			lines = append(lines, l)
		}
	}
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

// descriptionStart gives the first lines of a description that are not empty
// as a card's body, with a link to the pull request at url after them if there
// is more, in text or, if cut is true, after it.
func descriptionStart(text string, cut bool, url string) []chat.Line {
	var lines []string
	for _, l := range descriptionLines(text) {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > maxStartLines {
		cut = true
		lines = lines[:maxStartLines]
	}
	return cutLines(lines, maxStart, cut, url)
}

// lineBreaks turns every character that may be shown as a line break into one.
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

// descriptionLines splits a text into lines, with no space at their
// ends.
func descriptionLines(text string) []string {
	lines := strings.Split(lineBreaks.Replace(text), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRightFunc(l, unicode.IsSpace)
	}
	return lines
}

// cutLines makes lines of text, at most max of them by size, with one for the
// end of each line. If that leaves some out, or there is more that lines does
// not hold, the last line ends with an ellipsis and a link to url.
func cutLines(lines []string, max int, more bool, url string) []chat.Line {
	var out []chat.Line
	for _, l := range lines {
		kept := cutWords(l, max)
		if kept != l {
			more = true
			if kept == "" {
				break
			}
		}
		out = append(out, chat.Line{chat.Text(kept)})
		if kept != l {
			break
		}
		max--
		for _, r := range l {
			max -= size(r)
		}
	}
	if more && len(out) > 0 {
		last := len(out) - 1
		out[last] = append(out[last], chat.Text("…  "), chat.Link(url, "Read more"))
	}
	return out
}

// cutWords gives text, or if its size is more than max, its start, ending
// after a word unless its first word is larger than that.
func cutWords(text string, max int) string {
	word := 0
	for i, r := range text {
		if unicode.IsSpace(r) {
			word = i
		}
		if max -= size(r); max < 0 {
			if cut := strings.TrimRightFunc(text[:word], unicode.IsSpace); cut != "" {
				return cut
			}
			return strings.TrimRightFunc(text[:i], unicode.IsSpace)
		}
	}
	return text
}
