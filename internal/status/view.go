package status

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// page is what the template draws.
type page struct {
	Drawn string
	// Danger is drawn above everything else.
	Danger   []string
	Sections []section
}

// section is one part of the page: lines, some of them problems, in the
// order they are drawn.
type section struct {
	Name  string
	Note  string
	Lines []line
}

// line is one line of a section.
type line struct {
	Text    string
	Problem bool
}

func (s *section) line(text string)    { s.Lines = append(s.Lines, line{Text: text}) }
func (s *section) problem(text string) { s.Lines = append(s.Lines, line{Text: text, Problem: true}) }

// view turns the facts, this copy's state and the time the page is drawn
// into the page.
func view(f Facts, c Copy, now time.Time) page {
	return page{
		Drawn:  at(now),
		Danger: f.App.Danger,
		Sections: []section{
			appSection(f.App),
			webhooksSection(f.Webhooks),
			installationsSection(f.Installations),
			slackSection(f.Slack),
			queueSection(f.Queue, c.Started, now),
			catchUpSection(f.CatchUp, c.Started, now),
			alertsSection(f.Alerts),
			accessSection(f.Access),
			copySection(c),
		},
	}
}

// unread is the line for a fact that could not be read.
func unread(err error) string { return "Could not be read: " + err.Error() }

func appSection(a App) section {
	s := section{Name: "GitHub App"}
	if a.Err != nil {
		s.problem(unread(a.Err))
		return s
	}
	s.line(fmt.Sprintf("%s (%s), owned by %s.", a.Name, a.Slug, a.Owner))
	if a.PublicErr != nil {
		s.line("Whether the app is public, so that anyone can install it, could not be checked: " + a.PublicErr.Error())
	}
	if len(a.Differences) == 0 {
		s.line("Its permissions and events are what this release needs.")
		return s
	}
	for _, d := range a.Differences {
		s.problem(sentence(d))
	}
	return s
}

func webhooksSection(w Webhooks) section {
	s := section{Name: "Webhooks", Note: "GitHub's most recent webhooks, and whether PullCue accepted them."}
	switch {
	case w.Err != nil:
		s.problem(unread(w.Err))
		return s
	case w.Sent == 0:
		s.problem("No webhook has arrived. GitHub's log of recent webhooks is empty.")
		return s
	case w.Accepted == 0:
		s.problem(fmt.Sprintf("No webhook has arrived. PullCue accepted none of GitHub's %s.", recent(w.Sent)))
	default:
		s.line(fmt.Sprintf("PullCue accepted %d of GitHub's %s.", w.Accepted, recent(w.Sent)))
	}
	d := w.Newest
	if d.Accepted {
		s.line(fmt.Sprintf("The newest, %s at %s, was accepted.", event(d), at(d.At)))
	} else {
		s.problem(refused(d) + ": " + answer(d) + ".")
	}
	return s
}

// refused starts the sentence for a newest webhook that was not accepted. How
// it was answered comes after it.
func refused(d Delivery) string {
	return fmt.Sprintf("The newest, %s at %s, was not accepted", event(d), at(d.At))
}

// recent names the number of recent webhooks.
func recent(n int) string {
	if n == 1 {
		return "1 most recent webhook"
	}
	return strconv.Itoa(n) + " most recent webhooks"
}

// event names a delivery's event and action, as GitHub's log does.
func event(d Delivery) string {
	if d.Action == "" {
		return d.Event
	}
	return d.Event + "." + d.Action
}

// answer says how a delivery was answered, from GitHub's summary and the
// status code.
func answer(d Delivery) string {
	outcome := strings.TrimSpace(d.Outcome)
	code := strconv.Itoa(d.Code)
	switch {
	case d.Code == 0 && outcome == "":
		return "no answer"
	case d.Code == 0, strings.HasPrefix(outcome, code):
		return outcome
	case outcome == "":
		return code
	}
	return code + " " + outcome
}

func installationsSection(in Installations) section {
	s := section{Name: "Installations"}
	if in.Err != nil {
		s.problem(unread(in.Err))
		return s
	}
	if p := notInstalled(in); p != "" {
		s.problem(p)
	}
	for _, i := range in.List {
		switch {
		case i.Suspended:
			s.problem(suspended(i))
		case i.RepositoriesErr != nil:
			s.problem(i.Account + ": the repositories could not be counted: " + i.RepositoriesErr.Error())
		case i.Repositories == 0:
			s.problem(i.Account + ": no repositories. Choose some in the installation's settings in GitHub.")
		case i.Repositories == 1:
			s.line(i.Account + ": 1 repository.")
		default:
			s.line(fmt.Sprintf("%s: %d repositories.", i.Account, i.Repositories))
		}
	}
	if p := ignored(in); p != "" {
		s.problem(p)
	}
	return s
}

// notInstalled is the sentence for an app with no installation that PullCue
// serves, or "" if it has one.
func notInstalled(in Installations) string {
	switch {
	case len(in.List) > 0:
		return ""
	case len(in.Ignored) > 0:
		return "The app is not installed on the account that owns it. Open the app in GitHub and choose Install App."
	}
	return "The app is installed nowhere. Open the app in GitHub and choose Install App."
}

// suspended is the sentence for a suspended installation.
func suspended(i Installation) string {
	return i.Account + ": suspended, so GitHub sends PullCue nothing from it."
}

// ignored is the sentence that names the installations PullCue ignores, or
// "" if there are none.
func ignored(in Installations) string {
	n := len(in.Ignored)
	if n == 0 {
		return ""
	}
	names := in.Ignored[:min(n, ignoredShown)]
	text := "Ignored, because PullCue serves only the account that owns the app: " + strings.Join(names, ", ")
	if more := n - len(names); more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text + "."
}

// ignoredShown is how many of the ignored installations the page names.
// Anyone can add to them while the app is public.
const ignoredShown = 10

func slackSection(sl Slack) section {
	s := section{Name: "Slack"}
	if sl.Err != nil {
		s.problem(unread(sl.Err))
		if sl.Reason != "" {
			s.problem(sl.Reason)
		}
		return s
	}
	if sl.OrgLevel {
		s.line(fmt.Sprintf("%s, as %s.", capital(sl.Model), sl.Bot))
	} else {
		s.line(fmt.Sprintf("%s, in the %s workspace, as %s.", capital(sl.Model), sl.Workspace, sl.Bot))
	}
	for _, p := range sl.Problems {
		s.problem(p)
	}
	if !sl.OrgLevel {
		return s
	}
	switch {
	case sl.WorkspacesErr != nil:
		s.problem("The workspaces it has been added to could not be read: " + sl.WorkspacesErr.Error())
	case len(sl.Workspaces) == 0:
		s.problem(noWorkspace(sl))
	case len(sl.Workspaces) == 1:
		s.line("Added to 1 workspace: " + sl.Workspaces[0] + ".")
	default:
		s.line(fmt.Sprintf("Added to %d workspaces: %s.", len(sl.Workspaces), strings.Join(sl.Workspaces, ", ")))
	}
	return s
}

// noWorkspace is the sentence for an org-level install that has been added to
// no workspace, or "" for any other install.
func noWorkspace(sl Slack) string {
	if !sl.OrgLevel || len(sl.Workspaces) > 0 {
		return ""
	}
	return "It has been added to no workspace, so nobody can use it. An Org Admin adds it to each workspace that should have it."
}

// queueStale is how long after this copy last read the queue, or after it started,
// the page says that it cannot. A copy reads it every 15 seconds.
const queueStale = time.Minute

// queueSection shows what is waiting to be sent, and how this copy's sends go.
// started is when this copy started.
func queueSection(q Queue, started, now time.Time) section {
	s := section{Name: "Queue", Note: "The notifications that are waiting to be sent."}
	read := q.ReadAt
	if read.IsZero() {
		read = started
	}
	unread := now.Sub(read) > queueStale
	switch {
	case unread:
		s.problem("The queue could not be read since " + at(read) + ". The log says why.")
	case q.ReadAt.IsZero():
		s.line("Waiting: not read yet.")
	case q.Waiting == 0:
		s.line("Waiting: nothing.")
	default:
		s.line(fmt.Sprintf("Waiting: %s for %s. The oldest has waited %s.",
			count(q.Waiting, "entry", "entries"), count(q.Destinations, "person or channel", "people and channels"), waited(now.Sub(q.Oldest))))
	}
	if q.Held > 0 {
		s.line(fmt.Sprintf("Late: %s held, until %s at the latest.", count(q.Held, "entry", "entries"), at(q.HeldUntil)))
	}
	if len(q.Troubles) == 0 && !unread {
		s.line("This copy: sending.")
	}
	for _, t := range q.Troubles {
		text := "This copy: sending to " + t.Service + " has failed since " + at(t.Since) + "."
		if t.Answer != "" {
			text += " The last answer from " + t.Service + ": " + strings.TrimSuffix(t.Answer, ".") + "."
		}
		if t.Diagnosis != "" {
			text += " " + sentence(t.Diagnosis)
		}
		s.problem(text)
	}
	s.line(fmt.Sprintf("Since this copy started: %d refused, %d expired.", q.Refused, q.Expired))
	return s
}

// count writes a number of things.
func count(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + more
}

// waited writes how long something has waited, in seconds, minutes or hours.
func waited(d time.Duration) string {
	switch {
	case d < time.Minute:
		return count(int(max(d, 0)/time.Second), "second", "seconds")
	case d < 2*time.Hour:
		return count(int(d/time.Minute), "minute", "minutes")
	}
	return count(int(d/time.Hour), "hour", "hours")
}

// catchUpProblem is the sentence for a deployment where no catch-up pass has
// finished for longer than CatchUpStale, or "" if one has. A copy that
// started later than the last pass is given the same time from its start,
// since PullCue may have been stopped in between.
func catchUpProblem(c CatchUp, started, now time.Time) string {
	from, since := started, "PullCue started at "+at(started)
	if c.Found {
		since = at(c.FinishedAt)
		if c.FinishedAt.After(started) {
			from = c.FinishedAt
		}
	}
	if now.Sub(from) <= CatchUpStale {
		return ""
	}
	return "No catch-up pass has finished since " + since +
		", so webhooks PullCue missed are not being asked for again. The log says why."
}

// catchUpSection shows the last finished pass. started is when this copy
// started.
func catchUpSection(c CatchUp, started, now time.Time) section {
	s := section{Name: "Catch-up", Note: "PullCue asks GitHub to send again the webhooks it missed."}
	switch {
	case c.Err != nil:
		s.problem(unread(c.Err))
		return s
	case !c.Found:
		s.line("No pass has finished yet.")
	default:
		s.line("The last pass finished at " + at(c.FinishedAt) + ".")
	}
	if p := catchUpProblem(c, started, now); p != "" {
		s.problem(p)
	}
	return s
}

func alertsSection(a AlertsTo) section {
	s := section{Name: "Alerts"}
	switch {
	case a.UserID != "":
		s.line("Problems are sent to the user " + a.UserID + ".")
		return s
	case a.ChannelID == "":
		s.line("Alerts are off. PullCue posts in Slack when something here needs attention, once PULLCUE_ALERTS_TO names a channel or a user.")
		return s
	}
	s.line("Problems are posted to the channel " + a.ChannelID + ".")
	switch {
	case a.Err != nil:
		s.problem(unread(a.Err))
	case !a.InChannel:
		s.problem("PullCue is not in the channel. It joins a public channel by itself. If the channel is private, type /invite @PullCue there.")
	}
	return s
}

// accessSection says who can read the page, on the local port and then on the
// main port.
func accessSection(a Access) section {
	s := section{Name: "This page"}
	if a.Loopback {
		s.line("Served without sign-in on the local port, " + a.LocalAddr + ".")
	} else {
		s.problem("Served without sign-in on " + a.LocalAddr +
			", which is not a loopback address, so anyone who can reach that port can read this page.")
	}
	switch {
	case a.BehindProxy:
		s.line("Served on the main port without sign-in, because PULLCUE_STATUS_BEHIND_PROXY is set. What is in front of PullCue must protect it.")
	case a.SignIn != nil:
		s.Lines = append(s.Lines, signInLine(*a.SignIn))
	default:
		s.line("Not served on the main port.")
	}
	return s
}

// signInLine says who can sign in to see the page on the main port, or why
// nobody can.
func signInLine(in SignIn) line {
	const check = ", so nobody can sign in. Check PULLCUE_STATUS_GITHUB_TEAM."
	switch {
	case in.Err != nil:
		return line{"Who can sign in could not be read: " + in.Err.Error(), true}
	case in.Team != "" && !in.Installed:
		return line{"The GitHub App is not installed on " + in.Org + check, true}
	case in.Team != "" && !in.Found:
		return line{in.Org + " has no team " + in.Team + " that PullCue can see" + check, true}
	case in.Team != "":
		return line{"Served on the main port to members of the GitHub team " + in.Org + "/" + in.Team + ", who sign in with GitHub.", false}
	case len(in.Accounts) == 0:
		return line{"PullCue serves no installation, so nobody can sign in.", true}
	case in.Personal:
		return line{"Served on the main port to " + in.Accounts[0] + ", who signs in with GitHub.", false}
	}
	return line{"Served on the main port to members of " + and(in.Accounts) + ", who sign in with GitHub.", false}
}

// and joins names as a sentence does: "a", "a and b", "a, b and c".
func and(names []string) string {
	last := len(names) - 1
	if last < 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

func copySection(c Copy) section {
	s := section{Name: "This copy", Note: "Each running copy of PullCue has its own connection to Slack. This is the copy that drew this page."}
	s.line("Version " + c.Version + ", started at " + at(c.Started) + ".")
	switch {
	case c.Since.IsZero():
		s.problem("Slack socket: not connected yet.")
	case c.Connected:
		s.line("Slack socket: connected since " + at(c.Since) + ".")
	default:
		s.problem("Slack socket: not connected since " + at(c.Since) + ". The log says why.")
	}
	if c.AlertFailed {
		s.problem("Alerts: the last post failed at " + at(c.AlertFailure.At) + ": " + c.AlertFailure.Reason)
	}
	return s
}

// at writes a time for the page, in UTC to the second.
func at(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") }

// sentence starts s with a capital and ends it with a full stop.
func sentence(s string) string {
	s = capital(s)
	if s != "" && !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// capital starts s with a capital.
func capital(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}
