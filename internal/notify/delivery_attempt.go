// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/pullcue/pullcue/internal/queue"
	"github.com/pullcue/pullcue/internal/records"
)

// attempt is what the tries of one job have done for a pull request so far, when
// the job has to be tried again. A run can need more calls than the platform
// takes in a minute, or than there is time for, so each try begins where the last
// one ended.
//
// It is noted with the other notes until the job is done. If the job's entries are
// dropped before that, the note stays until the next job about the pull request,
// which does not use it.
type attempt struct {
	// Entry is the job's first entry about the pull request. An attempt that was
	// noted for another is over.
	Entry string `json:"entry"`
	// Edited is what the last edit was to show, if it got an answer: a state for a
	// channel's post, or for a checks failed DM what sumOf gives for its checks.
	// Refused says why that edit was refused, if it was. Both are emptied before
	// another edit is made.
	Edited  string `json:"edited,omitempty"`
	Refused string `json:"refused,omitempty"`
	// Reactions are those that got an answer, by event key and name, with why each
	// was refused, or nothing if it was added.
	Reactions map[string]map[string]string `json:"reactions,omitempty"`
}

// attemptOf is the attempt that an item goes on with.
func attemptOf(it queue.Item) attempt {
	name := fmt.Sprintf("%s/%d", it.Entry.Saved.UTC().Format(time.RFC3339Nano), it.Entry.N)
	var a attempt
	if err := json.Unmarshal([]byte(it.Notes[noteTry]), &a); err != nil || a.Entry != name {
		return attempt{Entry: name}
	}
	return a
}

// reacted notes the answer to a reaction for an event key.
func (a *attempt) reacted(key, name, refused string) {
	if a.Reactions == nil {
		a.Reactions = map[string]map[string]string{}
	}
	if a.Reactions[key] == nil {
		a.Reactions[key] = map[string]string{}
	}
	a.Reactions[key][name] = refused
}

// notesFor gives the notes to keep. If the job has to be tried again, what was
// done for it so far is among them.
func (s *standing) notesFor(again bool) map[string]string {
	if !again || s.attempt.Edited == "" && len(s.attempt.Reactions) == 0 {
		return s.notes
	}
	// It holds only texts, which can always be written.
	text, _ := json.Marshal(s.attempt)
	notes := maps.Clone(s.notes)
	if notes == nil {
		notes = map[string]string{}
	}
	notes[noteTry] = string(text)
	return notes
}

// sumOf is a short text that is the same only for the same checks.
func sumOf(checks []records.FailedCheck) string {
	h := sha256.New()
	for _, c := range checks {
		_, _ = fmt.Fprintf(h, "%q %q %q %t\n", c.Name, c.Result, c.URL, c.Required)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
