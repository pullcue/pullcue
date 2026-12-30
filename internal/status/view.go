// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package status

import (
	"cmp"
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// page is what the template draws.
type page struct {
	Drawn  string
	Groups []group
	// Note is drawn under the groups.
	Note string
}

// group is one table of the page: rows about the same thing.
type group struct {
	Name string
	Rows []row
}

// row is one row of a table: what it is about, and lines that say how it
// stands, some of them problems, in the order they are drawn.
type row struct {
	Name string
	// ID is the row's anchor, which the summary links to.
	ID string
	// Off is whether the row is about something that is turned off.
	Off   bool
	Lines []line
}

// line is one line of a row. Text between backticks is drawn as code.
type line struct {
	Text    string
	Problem bool
}

func (r *row) line(text string)    { r.Lines = append(r.Lines, line{Text: text}) }
func (r *row) problem(text string) { r.Lines = append(r.Lines, line{Text: text, Problem: true}) }

// Problem is whether any of the row's lines is a problem.
func (r row) Problem() bool {
	for _, l := range r.Lines {
		if l.Problem {
			return true
		}
	}
	return false
}

// mention is a row named in the summary, after Sep, which joins the names
// as a sentence does.
type mention struct{ Sep, Name, ID string }

// Rows are all the rows of the page, in the order they are drawn.
func (p page) Rows() []row {
	var rows []row
	for _, g := range p.Groups {
		rows = append(rows, g.Rows...)
	}
	return rows
}

// Count says how many rows have a problem, or is "" when none has.
func (p page) Count() string {
	switch n := len(p.Mentions()); n {
	case 0:
		return ""
	case 1:
		return "1 thing needs attention"
	default:
		return strconv.Itoa(n) + " things need attention"
	}
}

// Mentions are the rows with a problem, as the summary names them.
func (p page) Mentions() []mention {
	var m []mention
	for _, r := range p.Rows() {
		if r.Problem() {
			m = append(m, mention{Sep: ", ", Name: r.Name, ID: r.ID})
		}
	}
	if len(m) > 0 {
		m[0].Sep = ""
	}
	if len(m) > 1 {
		m[len(m)-1].Sep = " and "
	}
	return m
}

// copiesNote says which rows are about this copy alone.
const copiesNote = "If you run several copies of PullCue, each has its own connection to Slack. " +
	"“Connection to Slack”, “Version”, how many notifications “Missed webhooks” counts, what “Notifications” says about sending and whether the last alert could be posted are about the copy that answered this request."

// view turns the facts, this copy's state and the time the page is drawn
// into the page.
func view(f Facts, c Copy, now time.Time) page {
	return page{
		Drawn: at(now),
		Groups: []group{
			{Name: "GitHub", Rows: []row{
				appRow(f.App),
				installedRow(f.Installations),
				webhooksRow(f.Webhooks, f.FirstStart),
				missedRow(f.Rounds, c.Started, now),
			}},
			{Name: "Slack", Rows: []row{
				slackRow(f.Slack),
				connectionRow(c),
				notificationsRow(f.Queue, c.Started, now),
				alertsRow(f.Alerts, c),
			}},
			{Name: "PullCue", Rows: []row{
				versionRow(c),
				pageRow(f.Access),
			}},
		},
		Note: copiesNote,
	}
}

// rich draws a line's text, with what stands between backticks as code. A
// backtick without its pair is drawn as it is.
func rich(text string) template.HTML {
	parts := strings.Split(text, "`")
	var b strings.Builder
	for i, part := range parts {
		part = template.HTMLEscapeString(part)
		switch {
		case i%2 == 0:
			b.WriteString(part)
		case i == len(parts)-1:
			b.WriteString("`" + part)
		default:
			b.WriteString("<code>" + part + "</code>")
		}
	}
	return template.HTML(b.String()) //nolint:gosec // Every part is escaped above.
}

// code marks text that the page and an alert show as code.
func code(s string) string { return "`" + strings.ReplaceAll(s, "`", "'") + "`" }

// unread is the line for a fact that could not be read.
func unread(err error) string { return "PullCue could not check this: " + err.Error() }

func appRow(a App) row {
	r := row{Name: "GitHub App", ID: "github-app"}
	if a.Err != nil {
		r.problem(unread(a.Err))
		return r
	}
	who := fmt.Sprintf("%s, owned by %s.", cmp.Or(a.Name, a.Slug), a.Owner)
	if len(a.Differences) == 0 {
		r.line(who + " It has every permission and event that this version of PullCue needs.")
	} else {
		r.line(who)
	}
	for _, d := range a.Differences {
		r.problem(sentence(d))
	}
	for _, e := range a.Excess {
		r.problem(e)
	}
	for _, p := range a.Public {
		r.problem(p)
	}
	if a.PublicErr != nil {
		r.line("PullCue could not check whether the GitHub App is public: " + a.PublicErr.Error())
	}
	return r
}

// place names where an installation is, such as github.com/acme.
func (in Installations) place(i Installation) string {
	return cmp.Or(in.Host, "github.com") + "/" + i.Account
}

func installedRow(in Installations) row {
	r := row{Name: "Installed on", ID: "installed-on"}
	if in.Err != nil {
		r.problem(unread(in.Err))
		return r
	}
	if p := notInstalled(in); p != "" {
		r.problem(p)
	}
	for _, i := range in.List {
		place := in.place(i)
		switch {
		case i.Suspended:
			r.problem(suspended(place))
		case i.RepositoriesErr != nil:
			r.problem(place + ". PullCue could not count its repositories: " + i.RepositoriesErr.Error())
		case i.Repositories == 0:
			r.problem(place + ", with access to no repositories. Choose some in the installation's settings on GitHub.")
		default:
			r.line(place + ", with access to " + count(i.Repositories, "repository", "repositories") + ".")
		}
	}
	if p := ignored(in); p != "" {
		r.problem(p)
	}
	return r
}

// notInstalled is the sentence for an app with no installation that PullCue
// works for, or "" if it has one.
func notInstalled(in Installations) string {
	switch {
	case len(in.List) > 0:
		return ""
	case len(in.Ignored) > 0:
		return "The GitHub App is not installed on the account that owns it. Open it on GitHub and choose Install App."
	}
	return "The GitHub App is not installed anywhere. Open it on GitHub and choose Install App."
}

// suspended is the sentence for a suspended installation at the place.
func suspended(place string) string {
	return "The installation on " + place + " is suspended, so GitHub sends PullCue nothing from it."
}

// ignored names the accounts that PullCue has yet to uninstall itself from, or
// "" if there are none.
func ignored(in Installations) string {
	n := len(in.Ignored)
	if n == 0 {
		return ""
	}
	names := in.Ignored[:min(n, ignoredShown)]
	text := "The GitHub App is installed on these accounts, which do not own it: " +
		strings.Join(names, ", ")
	if more := n - len(names); more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text + ". PullCue tries every 5 minutes to uninstall itself from them. If it fails, the log says why."
}

// ignoredShown is how many of those accounts the page names.
// Anyone can add to them while the app is public.
const ignoredShown = 10

// webhooksRow shows GitHub's most recent webhooks. first is PullCue's first start.
func webhooksRow(w Webhooks, first FirstStart) row {
	r := row{Name: "Webhooks", ID: "webhooks"}
	var accepted string
	switch {
	case w.Err != nil:
		r.problem(unread(w.Err))
		return r
	case w.Sent == 0:
		r.problem("GitHub has sent PullCue no webhooks in the last 3 days, which is as far back as its log goes.")
		return r
	case w.refusedInSetup(w.Newest, first):
		r.line(sentDuringSetup(w.Newest, first))
		return r
	case w.Accepted == 0 && w.Sent == 1:
		r.problem("PullCue did not accept the last webhook that GitHub sent.")
	case w.Accepted == 0:
		r.problem(fmt.Sprintf("PullCue accepted none of the last %d webhooks that GitHub sent.", w.Sent))
	case w.Sent == 1:
		accepted = "PullCue accepted the last webhook that GitHub sent."
	case w.Accepted == w.Sent:
		accepted = fmt.Sprintf("PullCue accepted all of the last %d webhooks that GitHub sent.", w.Sent)
	default:
		accepted = fmt.Sprintf("PullCue accepted %d of the last %d webhooks that GitHub sent.", w.Accepted, w.Sent)
	}
	d := w.Newest
	if d.Accepted {
		r.line(strings.TrimSpace(accepted + " The latest, " + code(event(d)) + ", arrived at " + at(d.At) + "."))
		return r
	}
	if accepted != "" {
		r.line(accepted)
	}
	text := latestFailed(d)
	if advice := webhookAdvice(d.Code); advice != "" {
		text += " " + advice
	}
	r.problem(text)
	return r
}

// sentDuringSetup is the sentences for a newest attempt from before PullCue
// first started normally, which setup mode refused. It is no problem, and does not look like one.
func sentDuringSetup(d Delivery, first FirstStart) string {
	s := "GitHub sent the latest webhook, " + code(event(d)) + " at " + at(d.At) + ", while PullCue was being set up, so PullCue did not take it."
	switch {
	case !d.AskedAfterSetup:
		return s + " None has arrived since."
	case first.SetupPending:
		return s + " PullCue will ask GitHub to send it again."
	}
	return s + " PullCue has asked GitHub to send it again."
}

// latestFailed is the sentences for a newest attempt to send a webhook that
// was not accepted, with how it was answered.
func latestFailed(d Delivery) string {
	return fmt.Sprintf("The latest attempt, %s at %s, failed. ", code(event(d)), at(d.At)) + gotAnswer(d)
}

// gotAnswer is the sentence that says how a delivery was answered.
func gotAnswer(d Delivery) string {
	if a := answer(d); a != "" {
		return "GitHub got the answer " + code(a) + "."
	}
	return "GitHub got no answer."
}

// event names a delivery's event and action, as GitHub's log does.
func event(d Delivery) string {
	if d.Action == "" {
		return d.Event
	}
	return d.Event + "." + d.Action
}

// answer says how a delivery was answered, from GitHub's summary and the
// status code, or is "" if there was no answer.
func answer(d Delivery) string {
	outcome := strings.TrimSpace(d.Outcome)
	code := strconv.Itoa(d.Code)
	switch {
	case d.Code == 0, strings.HasPrefix(outcome, code):
		return outcome
	case outcome == "":
		return code
	}
	return code + " " + outcome
}

// stale reports whether something has gone on for longer than RoundsStale. A copy that
// started later than since is given the same time from its start, because PullCue may
// have been stopped in between. known is false while such a copy still has some of it
// left: the copies before it may have found a problem that is not over.
func stale(since, started, now time.Time) (is, known bool) {
	if now.Sub(since) <= RoundsStale {
		return false, true
	}
	is = now.Sub(started) > RoundsStale
	return is, is
}

// later is the later of two times.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// unlisted is the sentence for a copy that has not learned for longer than RoundsStale
// which accounts there are, or "" if there is no such problem or, with known false, if
// this copy cannot tell.
func unlisted(rs Rounds, started, now time.Time) (problem string, known bool) {
	if rs.Listed {
		return "", true
	}
	if is, known := stale(time.Time{}, started, now); !is {
		return "", known
	}
	return "PullCue started at " + at(started) + " and has not been able to read since then which accounts the GitHub App is installed on.", true
}

// unasked is the sentence for an account that PullCue has not finished asking about for
// longer than RoundsStale. It returns what unlisted does if there is no such problem. A
// suspended installation has a problem of its own.
func unasked(a Account, started, now time.Time) (problem string, known bool) {
	if a.Suspended {
		return "", true
	}
	if is, known := stale(later(a.Since, a.Resumed), started, now); !is {
		return "", known
	}
	text := "PullCue has not finished asking GitHub what changed in " + a.Login + " since " + at(a.Since) + "."
	if !a.HeldUntil.IsZero() {
		text += " " + held(a)
	}
	return text, true
}

// held is the sentence for an account where GitHub limits PullCue's calls.
func held(a Account) string {
	return "GitHub limits how many calls PullCue can make for " + a.Login + ", so PullCue waits until " + at(a.HeldUntil) + " before it asks again."
}

// stuck is the sentence for an account with a pull request at which PullCue has failed
// for longer than RoundsStale. It returns what unlisted does if there is no such problem.
func stuck(a Account, started, now time.Time) (problem string, known bool) {
	if a.Failing == 0 || a.Suspended {
		return "", true
	}
	if is, known := stale(later(a.FailingSince, a.Resumed), started, now); !is {
		return "", known
	}
	return notUpToDate(a), true
}

// notUpToDate says how many pull requests of an account PullCue fails at. There is at
// least one.
func notUpToDate(a Account) string {
	since := " in " + a.Login + " since "
	if a.Failing > 1 {
		since = " in " + a.Login + ", the first of them since "
	}
	return "PullCue has not been able to check " + count(a.Failing, "pull request", "pull requests") + since + at(a.FailingSince) + "."
}

// missedRow shows how far PullCue has got with asking GitHub what changed. started is when
// this copy started.
func missedRow(rs Rounds, started, now time.Time) row {
	r := row{Name: "Missed webhooks", ID: "missed-webhooks"}
	if rs.Err != nil {
		r.problem(unread(rs.Err))
		return r
	}
	what := "Every " + waited(RoundEvery) + " PullCue asks GitHub which pull requests changed, to find what a missed webhook would have told it."
	var oldest time.Time
	finished := 0
	for _, a := range rs.Accounts {
		if a.Suspended || a.NotYet {
			continue
		}
		finished++
		if oldest.IsZero() || a.Since.Before(oldest) {
			oldest = a.Since
		}
	}
	unlisted, _ := unlisted(rs, started, now)
	switch {
	case finished == 1:
		what += " It last finished at " + at(oldest) + "."
	case finished > 1:
		what += " Of the accounts that it asks about, the one finished longest ago was finished at " + at(oldest) + "."
	case !rs.Listed && unlisted == "":
		what += " PullCue started at " + at(started) + " and has not read yet which accounts the GitHub App is installed on."
	}
	r.line(what)
	if unlisted != "" {
		r.problem(unlisted)
	}
	for _, a := range rs.Accounts {
		unasked, _ := unasked(a, started, now)
		switch {
		case a.Suspended:
			r.line("PullCue does not ask about " + a.Login + ", because the installation there is suspended.")
			continue
		case unasked != "":
			r.problem(unasked)
		case !a.HeldUntil.IsZero():
			r.line(held(a))
		case a.NotYet:
			r.line("PullCue has not finished asking about " + a.Login + " for the first time yet.")
		}
		stuck, _ := stuck(a, started, now)
		switch {
		case stuck != "":
			r.problem(stuck + " It keeps trying, and the log says what fails.")
		case a.Failing > 0:
			r.line(notUpToDate(a) + " It keeps trying.")
		}
	}
	if rs.Told > 0 {
		r.line("Since it started, PullCue has sent " + count(rs.Told, "notification", "notifications") + " because of what it found this way.")
	}
	return r
}

func slackRow(sl Slack) row {
	r := row{Name: "Slack App", ID: "slack-app"}
	if sl.Err != nil {
		if sl.Reason != "" {
			r.problem(sl.Reason)
		}
		r.problem(unread(sl.Err))
		return r
	}
	posts := " It posts as " + sl.Bot + "."
	switch {
	case sl.OrgLevel:
		r.line("Installed for a whole Enterprise Grid organisation." + posts)
	case sl.Grid:
		r.line("Installed in the " + sl.Workspace + " workspace, which belongs to an Enterprise Grid organisation." + posts)
	default:
		r.line("Installed in the " + sl.Workspace + " workspace." + posts)
	}
	for _, p := range sl.Problems {
		r.problem(p)
	}
	if !sl.OrgLevel {
		return r
	}
	switch {
	case sl.WorkspacesErr != nil:
		r.problem("PullCue could not check which workspaces the Slack App has been added to: " + sl.WorkspacesErr.Error())
	case len(sl.Workspaces) == 0:
		r.problem(noWorkspace(sl))
	default:
		r.line("It has been added to " + count(len(sl.Workspaces), "workspace", "workspaces") + ": " + and(sl.Workspaces) + ".")
	}
	return r
}

// noWorkspace is the sentence for an org-level install that has been added to
// no workspace, or "" for any other install.
func noWorkspace(sl Slack) string {
	if !sl.OrgLevel || len(sl.Workspaces) > 0 {
		return ""
	}
	return "Nobody can use PullCue yet, because the Slack App has not been added to a workspace. An Org Admin adds it to each workspace that should have it."
}

// notAnswering says what a copy without its connection to Slack cannot do.
const notAnswering = "so `/pullcue` and the Home tab may not answer. Notifications are still sent. The log says why."

// connectionRow shows this copy's connection to Slack.
func connectionRow(c Copy) row {
	r := row{Name: "Connection to Slack", ID: "connection"}
	switch {
	case c.Since.IsZero():
		r.problem("Not connected yet. PullCue has just started.")
	case c.Connected:
		r.line("Connected since " + at(c.Since) + ".")
	default:
		r.problem("Not connected since " + at(c.Since) + ", " + notAnswering)
	}
	return r
}

// queueStale is how long after this copy last read the queue, or after it started,
// the page says that it cannot. A copy reads it every 15 seconds.
const queueStale = time.Minute

// notificationsRow shows what is waiting to be sent, and how this copy's sends
// go. started is when this copy started.
func notificationsRow(q Queue, started, now time.Time) row {
	r := row{Name: "Notifications", ID: "notifications"}
	read := q.ReadAt
	if read.IsZero() {
		read = started
	}
	switch {
	case now.Sub(read) > queueStale:
		r.problem("PullCue has not been able to read the waiting notifications from its data store since " + at(read) + ". The log says why.")
	case q.ReadAt.IsZero():
		r.line("PullCue has just started and has not looked for waiting notifications yet.")
	case q.Waiting == 0:
		r.line("No notifications are waiting to be sent.")
	case q.Waiting == 1:
		r.line("1 notification is waiting to be sent. It has waited " + waited(now.Sub(q.Oldest)) + ".")
	default:
		r.line(fmt.Sprintf("%d notifications are waiting to be sent, to %s. The oldest has waited %s.",
			q.Waiting, count(q.Destinations, "person or channel", "people or channels"), waited(now.Sub(q.Oldest))))
	}
	if q.Held > 0 {
		held := strconv.Itoa(q.Held) + " late notifications are"
		if q.Held == 1 {
			held = "1 late notification is"
		}
		r.line(held + " held back until " + at(q.HeldUntil) + " at the latest, while PullCue catches up.")
	}
	for _, t := range q.Troubles {
		text := "PullCue has not been able to send to " + t.Service + " since " + at(t.Since) + ", and keeps trying."
		if t.Answer != "" {
			text += " " + t.Service + "'s last answer was " + code(strings.TrimSuffix(t.Answer, ".")) + "."
		}
		if t.Diagnosis != "" {
			text += " " + sentence(t.Diagnosis)
		}
		r.problem(text)
	}
	if d := dropped(q); d != "" {
		r.line(d)
	}
	return r
}

// dropped says how many notifications this copy has given up on since it
// started, or is "" if it has given up on none.
func dropped(q Queue) string {
	var parts []string
	if q.Refused > 0 {
		parts = append(parts, count(q.Refused, "notification", "notifications")+" that Slack refused")
	}
	switch {
	case q.Expired > 0 && len(parts) > 0:
		parts = append(parts, strconv.Itoa(q.Expired)+" that had waited 24 hours")
	case q.Expired > 0:
		parts = append(parts, count(q.Expired, "notification", "notifications")+" that had waited 24 hours")
	}
	if len(parts) == 0 {
		return ""
	}
	return "Since it started, PullCue has dropped " + and(parts) + ". The log has a line for each."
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

// alertsRow says where alerts go, and what keeps this copy from posting
// them.
func alertsRow(a AlertsTo, c Copy) row {
	r := row{Name: "Alerts", ID: "alerts"}
	switch {
	case a.UserID != "":
		user := code(a.UserID)
		if a.UserHandle != "" && a.UserHandle != a.UserID {
			user = code(a.UserHandle) + " (" + user + ")"
		}
		r.line("PullCue reports problems to the Slack user " + user + ", in a direct message.")
		switch {
		case a.Err != nil:
			r.problem("PullCue could not check that user: " + a.Err.Error())
		case !a.UserKnown:
			r.problem("Slack does not show PullCue a user with that ID, so the alerts may reach nobody. Check `PULLCUE_ALERTS_TO`.")
		case a.UserDeactivated:
			r.problem("That user's Slack account has been deactivated, so the alerts reach nobody. Set `PULLCUE_ALERTS_TO` to a channel or to another user, and restart PullCue.")
		}
	case a.ChannelID == "":
		r.Off = true
		r.line("Alerts are off. To have problems reported in Slack, set `PULLCUE_ALERTS_TO` to a channel or a user.")
	default:
		channel := code(a.ChannelID)
		if a.ChannelName != "" {
			channel = code("#" + a.ChannelName)
		}
		r.line("PullCue reports problems in the Slack channel " + channel + ".")
		switch {
		case a.Err != nil:
			r.problem("PullCue could not check whether it is in that channel: " + a.Err.Error())
		case !a.InChannel:
			r.problem("PullCue is not in that channel, so it cannot post there. It joins a public channel by itself. In a private one, type `/invite @PullCue`.")
		}
	}
	if c.AlertFailed {
		r.problem("The last alert could not be posted, at " + at(c.AlertFailure.At) + ": " + c.AlertFailure.Reason)
	}
	return r
}

func versionRow(c Copy) row {
	r := row{Name: "Version", ID: "version"}
	r.line(c.Version + ", running since " + at(c.Started) + ".")
	return r
}

// pageRow says who can open the page, on the local port and then at
// PullCue's address.
func pageRow(a Access) row {
	r := row{Name: "This page", ID: "this-page"}
	if a.Loopback {
		r.line("On the machine PullCue runs on, anyone can open it at " + code(a.LocalAddr) + " without signing in.")
	} else {
		// Not a problem: Docker needs such an address, and publishes the port
		// to the host's loopback.
		r.line("Anyone who can reach " + code(a.LocalAddr) +
			" can open it without signing in. That may include other machines, because the address is not a loopback one.")
	}
	url := "PullCue's own address"
	if a.URL != "" {
		url = code(a.URL)
	}
	switch {
	case a.BehindProxy:
		r.line("At " + url + ", anyone your proxy lets through can open it. PullCue asks for no sign-in there, because `PULLCUE_STATUS_BEHIND_PROXY` is set.")
	case a.SignIn != nil:
		r.Lines = append(r.Lines, signInLine(*a.SignIn, url))
	default:
		r.line("It cannot be opened at " + url + ".")
	}
	return r
}

// signInLine says who can sign in to see the page at url, or why nobody can.
func signInLine(in SignIn, url string) line {
	nobody := "Nobody can sign in to open it at " + url + ", because "
	const check = ". Check `PULLCUE_STATUS_GITHUB_TEAM`."
	who := ""
	switch {
	case in.Err != nil:
		return line{"PullCue could not check who can sign in: " + in.Err.Error(), true}
	case in.Team != "" && !in.Installed:
		return line{nobody + "the GitHub App is not installed on " + in.Org + check, true}
	case in.Team != "" && !in.Found:
		return line{nobody + "PullCue cannot find the GitHub team " + code(in.Org+"/"+in.Team) + check, true}
	case in.Team != "":
		who = "members of the GitHub team " + code(in.Org+"/"+in.Team)
	case len(in.Accounts) == 0:
		return line{nobody + "the GitHub App is not installed on any account that PullCue works for.", true}
	case in.Personal:
		who = "the GitHub user " + in.Accounts[0]
	case len(in.Accounts) == 1:
		who = "members of the GitHub organisation " + in.Accounts[0]
	default:
		who = "members of the GitHub organisations " + and(in.Accounts)
	}
	return line{"At " + url + ", " + who + " can open it after signing in with GitHub.", false}
}

// and joins names as a sentence does: "a", "a and b", "a, b and c".
func and(names []string) string {
	last := len(names) - 1
	if last < 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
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
