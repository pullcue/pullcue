// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package rules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pullcue/pullcue/internal/access"
	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// CheckLimit is how long adding, changing or deleting a rule may take, checks
// included, and how long listing the organisations may. It is one figure for
// several calls to GitHub, one after another. Nobody waits for the answer to a
// form meanwhile: whoever calls has given it already.
const CheckLimit = 22 * time.Second

// Limit is the most rules a channel can have. It keeps the list of them small.
const Limit = 5

// postCheckLimit is how long asking the chat platform whether PullCue can
// post in a channel may take. The answer is wanted inside Slack's 3 seconds
// for a command.
const postCheckLimit = time.Second

// announceLimit is how long posting the note of an added, changed or deleted
// rule in its channel may take. The note is posted after the save, apart from
// what the user is shown, so it does not count against CheckLimit.
const announceLimit = 10 * time.Second

// announceEvery is the time between two notes that one call leads to. Slack takes
// about one message a second in a channel.
const announceEvery = time.Second

// GitHub is what the service asks GitHub to check a rule: what the
// repository check asks, and the team and the installations.
type GitHub interface {
	access.GitHub
	// Team reads a team by its organisation and slug, asking as an
	// installation. ok is false if there is no such team.
	Team(ctx context.Context, installation int64, org, slug string) (team githubapp.Team, ok bool, err error)
	// TeamByID reads a team by its organisation's ID and its own, asking as an
	// installation. ok is false if there is no such team.
	TeamByID(ctx context.Context, installation, org, id int64) (team githubapp.Team, ok bool, err error)
	// Installations lists the app's installations, asking as the app.
	Installations(ctx context.Context) ([]githubapp.Installation, error)
}

// Edit is a rule as a user wrote it, with names and not IDs.
type Edit struct {
	// Channel is where a new rule posts. A change keeps the rule's channel.
	Channel chat.Channel
	// Number and Version name the rule a change applies to, and the version
	// of it that was read.
	Number  int
	Version records.Version
	// Org is the organisation, or personal account, that owns the rule's
	// repositories and team. A rule names one.
	Org string
	// Repositories are names in Org, separated by commas. One may also be
	// written Org/name.
	Repositories string
	// Team is a team's slug in Org, or Org/slug, or empty.
	Team string
	// RequireLabels and ExcludeLabels are labels separated by commas.
	RequireLabels string
	ExcludeLabels string
	// Card is the style of the rule's posts. Empty means the default.
	Card records.CardStyle
	// Ping is who the rule's posts mention: a user or a group. Zero means nobody.
	Ping records.Ping
	// The follow-up modes. Empty means none.
	OnApproval records.Mode
	OnReReview records.Mode
	OnMerge    records.Mode
	OnClose    records.Mode
}

// EditOf gives a stored rule as a user would write it, with the names it was
// saved with, for a form that changes it. Its organisation is the first
// repository's owner, and names in it are written without it.
func EditOf(r records.Rule) Edit {
	var org string
	if len(r.Repositories) > 0 {
		org, _, _ = strings.Cut(r.Repositories[0].Name, "/")
	}
	repos := make([]string, len(r.Repositories))
	for i, repo := range r.Repositories {
		repos[i] = NameIn(org, repo.Name)
	}
	e := Edit{
		Channel:       r.Channel,
		Number:        r.Number,
		Version:       r.Version,
		Org:           org,
		Repositories:  strings.Join(repos, ", "),
		RequireLabels: strings.Join(r.RequireLabels, ", "),
		ExcludeLabels: strings.Join(r.ExcludeLabels, ", "),
		Card:          r.Card,
		Ping:          r.Ping,
		OnApproval:    r.OnApproval,
		OnReReview:    r.OnReReview,
		OnMerge:       r.OnMerge,
		OnClose:       r.OnClose,
	}
	if r.Team != nil {
		e.Team = NameIn(org, r.Team.Name)
	}
	return e
}

// NameIn writes owner/name as name alone when owner is org, as a rule in org
// is written.
func NameIn(org, fullName string) string {
	if owner, name, ok := strings.Cut(fullName, "/"); ok && strings.EqualFold(owner, org) {
		return name
	}
	return fullName
}

// Field names a field of a rule, as a refusal points at it.
type Field string

// The fields. FieldNone is a refusal about the rule as a whole.
const (
	FieldNone          Field = ""
	FieldOrg           Field = "org"
	FieldRepositories  Field = "repositories"
	FieldTeam          Field = "team"
	FieldRequireLabels Field = "require_labels"
	FieldExcludeLabels Field = "exclude_labels"
	FieldPing          Field = "ping"
	FieldPingGroup     Field = "ping_group"
	FieldCard          Field = "card_style"
	FieldOnApproval    Field = "notify_on_approval"
	FieldOnReReview    Field = "notify_on_re_review"
	FieldOnMerge       Field = "notify_on_merge"
	FieldOnClose       Field = "notify_on_close"
)

// Fields are the fields in the order a form shows them, the rule as a whole
// first.
var Fields = []Field{FieldNone, FieldOrg, FieldRepositories, FieldTeam, FieldRequireLabels, FieldExcludeLabels,
	FieldPing, FieldPingGroup, FieldCard, FieldOnApproval, FieldOnReReview, FieldOnMerge, FieldOnClose}

// Reason is why a rule was refused.
type Reason string

// The reasons for a refusal.
const (
	// ReasonNotLinked means the user has no linked GitHub account, so what
	// they can read is unknown.
	ReasonNotLinked Reason = "not linked"
	// ReasonChanged means the rule was changed or deleted since it was read.
	ReasonChanged Reason = "changed"
	// ReasonCheck means a check failed. The fields say which.
	ReasonCheck Reason = "check failed"
	// ReasonTooSlow means the checks were not over within CheckLimit.
	ReasonTooSlow Reason = "too slow"
	// ReasonLimit means the channel has Limit rules already.
	ReasonLimit Reason = "limit"
)

// Refusal is a rule that was not saved or deleted, with a message a user can
// act on for each field at fault.
type Refusal struct {
	Reason Reason
	Fields map[Field]string
}

func (r *Refusal) Error() string {
	var parts []string
	for _, f := range Fields {
		msg, ok := r.Fields[f]
		if !ok {
			continue
		}
		if f == FieldNone {
			parts = append(parts, msg)
		} else {
			parts = append(parts, string(f)+": "+msg)
		}
	}
	return "rule refused (" + string(r.Reason) + "): " + strings.Join(parts, "; ")
}

// At names the fields at fault, for the log. The messages are not logged, since they
// hold what was typed.
func (r *Refusal) At() []string {
	var at []string
	for _, f := range Fields {
		if _, ok := r.Fields[f]; ok && f != FieldNone {
			at = append(at, string(f))
		}
	}
	return at
}

// refuse returns a refusal with one message.
func refuse(reason Reason, f Field, msg string) *Refusal {
	return &Refusal{Reason: reason, Fields: map[Field]string{f: msg}}
}

// The messages of refusals that do not depend on what was typed.
const (
	msgNotLinked = "Link your GitHub account first. PullCue needs it to check that you can read the notification's repositories."
	msgChanged   = "The notification was changed or deleted after you opened it."
	msgTooSlow   = "GitHub did not answer in time, so the notification could not be checked and was not saved. Save again in a minute."
	msgNoPost    = "PullCue is not in this channel, so it cannot post here. Invite PullCue to the channel, then save again."

	msgChangedDelete = "The notification was changed after you opened the list."
	msgTooSlowDelete = "GitHub did not answer in time, so PullCue could not check that you can delete the notification. Try again in a minute."
)

// LimitMessage says that a channel with n rules, Limit or more, takes no more.
func LimitMessage(n int) string {
	if n > Limit {
		return fmt.Sprintf("This channel has %d notifications set up, and PullCue allows %d. Delete %d to add another.", n, Limit, n-Limit+1)
	}
	return fmt.Sprintf("This channel has %d notifications set up, the most PullCue allows. Delete one to add another.", n)
}

// Service lists, adds, changes and deletes channel rules, checking each one
// first.
type Service struct {
	db     *records.DB
	github GitHub
	access *access.Checker
	dir    chat.Directory
	sender chat.Sender
	now    func() time.Time
	log    *slog.Logger
	// platform is the chat platform's name, as the notes give it.
	platform string
	// announcing counts the notes of changes still being posted.
	announcing sync.WaitGroup
}

// Deps is what a Service is built from.
type Deps struct {
	Records   *records.DB
	GitHub    GitHub
	Directory chat.Directory
	// Sender posts the note of each added, changed or deleted rule, and of a
	// ping that was removed, in the rule's channel. Nil posts nothing.
	Sender chat.Sender
	Now    func() time.Time
	// Log is where a failed check, a failed CanPost or a failed note is
	// reported. Nil discards it.
	Log *slog.Logger
	// Platform is the chat platform's name, as the note of a removed ping gives
	// it.
	Platform string
}

// NewService returns a Service.
func NewService(d Deps) *Service {
	log := d.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{db: d.Records, github: d.GitHub, access: access.NewChecker(d.GitHub), dir: d.Directory, sender: d.Sender, now: d.Now, log: log, platform: d.Platform}
}

// CanPost says whether PullCue can post in a channel, and so whether the
// channel's rules can post. If the chat platform cannot tell within
// postCheckLimit, the failure is logged and the answer is yes: PullCue then
// behaves as it would in a channel it is removed from after a rule is saved,
// where posts fail and are dropped, and nobody is told something false.
func (s *Service) CanPost(ctx context.Context, c chat.Channel) bool {
	ctx, cancel := context.WithTimeout(ctx, postCheckLimit)
	defer cancel()
	ok, err := s.dir.CanPost(ctx, c)
	if err != nil {
		s.log.Warn("could not check that PullCue is in a channel; going on as if it is", "channel", c.ID, "err", err)
		return true
	}
	return ok
}

// Organizations lists the organisations and personal accounts PullCue is
// installed on, which are those a rule can name, sorted by name. It takes at
// most CheckLimit.
func (s *Service) Organizations(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, CheckLimit)
	defer cancel()
	insts, err := s.github.Installations(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, inst := range insts {
		if login := inst.Account.Login; login != "" && !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, login) }) {
			out = append(out, login)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return out, nil
}

// List returns the rules that post to a channel, in number order. Anyone may
// list them.
func (s *Service) List(ctx context.Context, c chat.Channel) ([]records.Rule, error) {
	all, err := s.db.Rules(ctx)
	if err != nil {
		return nil, err
	}
	var out []records.Rule
	for _, r := range all {
		if r.Channel == c {
			out = append(out, r)
		}
	}
	return out, nil
}

// Add checks a new rule and saves it under a number no rule has had. A rule that
// fails a check, or is for a channel that has Limit rules, is refused with a
// *Refusal. The rules are counted before the checks, so two people who add the
// last one at the same moment can both succeed.
func (s *Service) Add(ctx context.Context, user chat.User, e Edit) (_ records.Rule, err error) {
	ctx, cancel := context.WithTimeout(ctx, CheckLimit)
	defer cancel()
	defer func(start time.Time) { err = s.failed(ctx, start, 0, err, msgTooSlow) }(time.Now())
	have, err := s.List(ctx, e.Channel)
	if err != nil {
		return records.Rule{}, err
	}
	if len(have) >= Limit {
		return records.Rule{}, refuse(ReasonLimit, FieldNone, LimitMessage(len(have)))
	}
	r, err := s.check(ctx, user, e, nil)
	if err != nil {
		return records.Rule{}, err
	}
	saved, err := s.db.AddRule(ctx, r)
	if err != nil {
		return records.Rule{}, err
	}
	s.announce(ctx, note{saved, chat.Line{
		chat.MentionUser(user), chat.Text(fmt.Sprintf(" added a channel notification: %s.", describe(saved)))}})
	return saved, nil
}

// Change checks a changed rule and saves it, if the rule is still as it was
// read. The user must be able to read the repositories it named before as
// well as after, except one it named before that no installation covers any
// more. A rule that fails a check, or has changed since it was read, is
// refused with a *Refusal.
func (s *Service) Change(ctx context.Context, user chat.User, e Edit) (_ records.Rule, err error) {
	ctx, cancel := context.WithTimeout(ctx, CheckLimit)
	defer cancel()
	defer func(start time.Time) { err = s.failed(ctx, start, e.Number, err, msgTooSlow) }(time.Now())
	if len(e.Version) == 0 {
		return records.Rule{}, refuse(ReasonChanged, FieldNone, msgChanged)
	}
	old, found, err := s.db.Rule(ctx, e.Number)
	if err != nil {
		return records.Rule{}, err
	}
	if !found || old.Version != e.Version {
		return records.Rule{}, refuse(ReasonChanged, FieldNone, msgChanged)
	}
	r, err := s.check(ctx, user, e, &old)
	if err != nil {
		return records.Rule{}, err
	}
	r.Number, r.Version = old.Number, old.Version
	saved, err := s.db.PutRule(ctx, r)
	if errors.Is(err, records.ErrConflict) {
		return records.Rule{}, refuse(ReasonChanged, FieldNone, msgChanged)
	}
	if err != nil {
		return records.Rule{}, err
	}
	text := fmt.Sprintf(" changed the channel notification for %s.", describe(old))
	if now := describe(saved); now != describe(old) {
		text += fmt.Sprintf(" It is now for %s.", now)
	}
	s.announce(ctx, note{saved, chat.Line{chat.MentionUser(user), chat.Text(text)}})
	return saved, nil
}

// Delete deletes a rule, if the user can read every repository it names
// that an installation still covers and the rule is still the version they
// saw. Deleting a rule that is not there succeeds. A refusal is a *Refusal.
func (s *Service) Delete(ctx context.Context, user chat.User, number int, version records.Version) (err error) {
	ctx, cancel := context.WithTimeout(ctx, CheckLimit)
	defer cancel()
	defer func(start time.Time) { err = s.failed(ctx, start, number, err, msgTooSlowDelete) }(time.Now())
	accounts, err := s.accounts(ctx, user)
	if err != nil {
		return err
	}
	r, found, err := s.asSeen(ctx, number, version)
	if err != nil || !found {
		return err
	}
	// A repository no installation covers any more is not checked, so that a
	// rule naming one that was deleted or left the installation can still be
	// deleted.
	checks := s.access.CheckAll(ctx, access.NewPeople(s.github, s.db, s.log), storedRepos(r), accounts)
	if err := access.FirstError(checks); err != nil {
		return err
	}
	if bad := access.Unreadable(access.Covered(checks)); len(bad) > 0 {
		return refuse(ReasonCheck, FieldNone, fmt.Sprintf(
			"You cannot delete this notification, because PullCue cannot find %s, which it names, or you cannot read it on GitHub.",
			joinOr(bad)))
	}
	// The checks can take a while, and someone may have changed the rule
	// meanwhile. The store deletes whatever version there is, so a change made
	// after this is still lost.
	if _, found, err = s.asSeen(ctx, number, version); err != nil || !found {
		return err
	}
	if err := s.db.DeleteRule(ctx, number); err != nil {
		return err
	}
	s.announce(ctx, note{r, chat.Line{
		chat.MentionUser(user), chat.Text(fmt.Sprintf(" deleted the channel notification for %s.", describe(r)))}})
	return nil
}

// asSeen reads a rule that a user is to delete, and refuses it if it is not the
// version they saw. found is false if there is no such rule.
func (s *Service) asSeen(ctx context.Context, number int, version records.Version) (r records.Rule, found bool, err error) {
	r, found, err = s.db.Rule(ctx, number)
	if err == nil && found && r.Version != version {
		return records.Rule{}, false, refuse(ReasonChanged, FieldNone, msgChangedDelete)
	}
	return r, found, err
}

// RemovePings takes the ping off every rule that pings a chat user whose account
// was deactivated, says so in each rule's channel, and returns how many there were.
// A ping that cannot be removed does not keep the others.
//
// The user is given by the ID alone, whatever tenant a ping is stored with. That
// is the tenant of whoever saved the rule, which need not be the tenant of the
// person they chose.
func (s *Service) RemovePings(ctx context.Context, userID string) (removed int, err error) {
	if userID == "" {
		return 0, errNoPing
	}
	return s.removePings(ctx, lostPing{
		is: func(p records.Ping) bool { return p.User.ID == userID },
		because: func(p records.Ping) chat.Line {
			return chat.Line{chat.MentionUser(p.User), chat.Text("'s " + s.platform + " account has been deactivated.")}
		},
		event: "ping removed from a rule, because the chat user was deactivated",
		who:   slog.String("chat_user", userID),
	})
}

// RemoveGroupPings does the same for a user group that was disabled.
func (s *Service) RemoveGroupPings(ctx context.Context, g chat.UserGroup) (removed int, err error) {
	if g.Group.ID == "" {
		return 0, errNoPing
	}
	return s.removePings(ctx, lostPing{
		is: func(p records.Ping) bool { return p.Group == g.Group },
		because: func(records.Ping) chat.Line {
			return chat.Line{chat.Text("the user group " + g.Handle + " has been disabled in " + s.platform + ".")}
		},
		event: "ping removed from a rule, because the user group was disabled",
		who:   slog.String("user_group", g.Group.ID),
	})
}

var errNoPing = errors.New("a rule that pings nobody has no ping to remove")

// lostPing is a ping that reaches nobody any more.
type lostPing struct {
	// is reports whether a rule's ping is this one.
	is func(records.Ping) bool
	// because says why it is removed, as the end of the note in the channel.
	because func(records.Ping) chat.Line
	// event is the log's line for one that was removed, and who its field with the ID.
	event string
	who   slog.Attr
}

// removePings takes a ping off every rule that has it.
func (s *Service) removePings(ctx context.Context, lost lostPing) (removed int, err error) {
	all, err := s.db.Rules(ctx)
	if err != nil {
		return 0, err
	}
	var notes []note
	var errs []error
	for _, r := range all {
		n, ok, err := s.removePing(ctx, r, lost)
		if err != nil {
			errs = append(errs, fmt.Errorf("removing the ping from rule %d: %w", r.Number, err))
		}
		if ok {
			notes = append(notes, n)
		}
	}
	s.announce(ctx, notes...)
	return len(notes), errors.Join(errs...)
}

// removePing takes the ping off one rule, as it was read, if the rule has it. If the
// rule has changed since, it is read again. So of several that remove the same ping,
// one does, and gets the note to post. Who saved the rule last, and when, stay
// as they are, because no person saved it.
func (s *Service) removePing(ctx context.Context, r records.Rule, lost lostPing) (n note, removed bool, err error) {
	for lost.is(r.Ping) {
		ping := r.Ping
		r.Ping = records.Ping{}
		_, err := s.db.PutRule(ctx, r)
		if err == nil {
			s.log.Info(lost.event, "rule", r.Number, "channel", r.Channel.ID, lost.who)
			why := chat.Text(fmt.Sprintf("PullCue removed the ping from the channel notification for %s, because ", describe(r)))
			return note{r, append(chat.Line{why}, lost.because(ping)...)}, true, nil
		}
		if !errors.Is(err, records.ErrConflict) {
			return note{}, false, err
		}
		var found bool
		if r, found, err = s.db.Rule(ctx, r.Number); err != nil || !found {
			return note{}, false, err
		}
	}
	return note{}, false, nil
}

// note is what a rule's channel is told about the rule.
type note struct {
	rule records.Rule
	line chat.Line
}

// announce posts a note in each rule's channel, in small print, saying who
// added, changed or deleted the rule, or why its ping was removed, so that nobody
// can change what a channel is told without the channel seeing it. The notes are
// posted apart from the caller, one after another and each with a limit of its
// own, so that the user sees the result without waiting for them. A note that
// cannot be posted is logged: the rule has changed already, and the user sees the
// result either way.
func (s *Service) announce(ctx context.Context, notes ...note) {
	if s.sender == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.announcing.Go(func() {
		for i, n := range notes {
			if i > 0 {
				time.Sleep(announceEvery)
			}
			s.post(ctx, n)
		}
	})
}

// post posts one note, and logs a failure.
func (s *Service) post(ctx context.Context, n note) {
	ctx, cancel := context.WithTimeout(ctx, announceLimit)
	defer cancel()
	if _, err := s.sender.Post(ctx, n.rule.Channel, chat.Message{Lines: []chat.Line{n.line}, Small: true}); err != nil {
		s.log.Warn("could not tell a channel that its rule changed", "rule", n.rule.Number, "channel", n.rule.Channel.ID, "err", err)
	}
}

// waitForNotes waits until every note of a change that has been started is
// posted, or has failed.
func (s *Service) waitForNotes() { s.announcing.Wait() }

// describe sums up what a stored rule matches, in one line, for the note of a
// change: its repositories, its team and its labels, as they were saved.
func describe(r records.Rule) string {
	var parts []string
	if r.Team != nil {
		parts = append(parts, "team "+r.Team.Name)
	}
	if len(r.RequireLabels) > 0 {
		parts = append(parts, "must have "+joinAnd(r.RequireLabels))
	}
	if len(r.ExcludeLabels) > 0 {
		parts = append(parts, "skip if labelled "+joinOr(r.ExcludeLabels))
	}
	if len(parts) == 0 {
		return repoNames(r)
	}
	return repoNames(r) + " (" + strings.Join(parts, ", ") + ")"
}

// repoNames lists a stored rule's repositories by the names they were saved
// with.
func repoNames(r records.Rule) string {
	names := make([]string, len(r.Repositories))
	for i, repo := range r.Repositories {
		names[i] = repo.Name
	}
	return strings.Join(names, ", ")
}

// failed is the error that adding, changing or deleting a rule returns when it
// ended in err. A refusal is as it is. Anything else is logged with how long it
// all took, since start, and running out of time becomes the refusal that says
// so, with msg. number is 0 for a new rule.
func (s *Service) failed(ctx context.Context, start time.Time, number int, err error, msg string) error {
	if err == nil {
		return nil
	}
	if _, refused := errors.AsType[*Refusal](err); refused {
		return err
	}
	s.log.Warn("could not check, save or delete a rule", "rule", number, "duration", time.Since(start), "err", err)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return refuse(ReasonTooSlow, FieldNone, msg)
	}
	return err
}

// accounts gives the GitHub accounts a chat user has linked, or the refusal for
// a user with none.
func (s *Service) accounts(ctx context.Context, user chat.User) ([]githubapp.Account, error) {
	links, err := s.db.LinksFor(ctx, user)
	if err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, refuse(ReasonNotLinked, FieldNone, msgNotLinked)
	}
	return access.Accounts(links), nil
}

// storedRepos are the repositories a stored rule names, each with its ID.
func storedRepos(r records.Rule) []access.Repo {
	out := make([]access.Repo, 0, len(r.Repositories))
	for _, repo := range r.Repositories {
		owner, name, _ := strings.Cut(repo.Name, "/")
		out = append(out, access.Repo{Owner: owner, Name: name, ID: repo.ID})
	}
	return out
}

// check runs every check on an edit and returns the rule to save, or a
// *Refusal naming each field at fault. old is the rule being changed, or nil
// for a new one.
func (s *Service) check(ctx context.Context, user chat.User, e Edit, old *records.Rule) (records.Rule, error) {
	accounts, err := s.accounts(ctx, user)
	if err != nil {
		return records.Rule{}, err
	}
	people := access.NewPeople(s.github, s.db, s.log)
	bad := map[Field]string{}
	r := records.Rule{
		Channel: e.Channel,
		Ping:    e.Ping,
		SavedBy: user,
		SavedAt: s.now(),
	}
	if old != nil {
		r.Channel = old.Channel
	}
	// Whether PullCue is in the channel is asked while GitHub is.
	var canPost bool
	var asking sync.WaitGroup
	asking.Go(func() { canPost = s.CanPost(ctx, r.Channel) })
	defer asking.Wait()

	// The repositories and team are names in the organisation, so they are
	// read only once it is known.
	var repos []access.Repo
	var team *access.Repo
	org := strings.TrimSpace(e.Org)
	if org == "" || strings.ContainsAny(org, "/ \t\r\n") {
		bad[FieldOrg] = "Choose the organisation that owns the repositories."
	} else {
		var msg string
		if repos, msg = parseRepos(org, e.Repositories); msg != "" {
			bad[FieldRepositories] = msg
		}
		if t := strings.TrimSpace(e.Team); t != "" {
			n, msg := parseName(org, t, "team")
			if msg != "" {
				bad[FieldTeam] = msg
			} else {
				team = &n
			}
		}
	}
	r.RequireLabels = parseLabels(e.RequireLabels)
	r.ExcludeLabels = parseLabels(e.ExcludeLabels)
	var both []string
	for _, l := range r.ExcludeLabels {
		if hasLabel(r.RequireLabels, l) {
			both = append(both, l)
		}
	}
	if len(both) > 0 {
		bad[FieldExcludeLabels] = "A label cannot be both required and skipped: " + joinAnd(both) + "."
	}
	r.Card = e.Card
	if r.Card == "" {
		r.Card = records.DefaultCardStyle
	}
	if !slices.Contains(records.CardStyles, r.Card) {
		bad[FieldCard] = "Choose one of " + nameList(records.CardStyles) + "."
	}
	if e.Ping.User != (chat.User{}) && e.Ping.Group != (chat.Group{}) {
		bad[FieldPingGroup] = "Choose a person or a user group, not both."
	} else if strings.ContainsFunc(e.Ping.Group.ID, notInID) {
		bad[FieldPingGroup] = "Choose a user group from the list."
	}
	for _, m := range []struct {
		field Field
		in    records.Mode
		out   *records.Mode
	}{
		{FieldOnApproval, e.OnApproval, &r.OnApproval},
		{FieldOnReReview, e.OnReReview, &r.OnReReview},
		{FieldOnMerge, e.OnMerge, &r.OnMerge},
		{FieldOnClose, e.OnClose, &r.OnClose},
	} {
		mode := m.in
		if mode == "" {
			mode = records.ModeNone
		}
		if !slices.Contains(records.Modes, mode) {
			bad[m.field] = "Choose one of " + nameList(records.Modes) + "."
		}
		*m.out = mode
	}

	_, badOrg := bad[FieldOrg]
	if _, badRepos := bad[FieldRepositories]; !badOrg && !badRepos {
		// The repositories the rule names now, and for a change those it
		// named before and no longer does, are all checked at once.
		// One the rule names already, by its stored name, is checked by its
		// stored ID.
		toCheck := slices.Clone(repos)
		var formerly []access.Repo
		if old != nil {
			for _, n := range storedRepos(*old) {
				i := slices.IndexFunc(repos, func(x access.Repo) bool { return strings.EqualFold(x.String(), n.String()) })
				if i < 0 {
					formerly = append(formerly, n)
				} else {
					toCheck[i].ID = n.ID
				}
			}
			toCheck = append(toCheck, formerly...)
		}
		checks := s.access.CheckAll(ctx, people, toCheck, accounts)
		if err := access.FirstError(checks); err != nil {
			return records.Rule{}, err
		}
		now, before := checks[:len(repos)], checks[len(repos):]
		if msg := missingNow(now, old); msg != "" {
			bad[FieldRepositories] = msg
		} else if missing := access.Unreadable(access.Covered(before)); len(missing) > 0 {
			// One the rule named before that no installation covers any
			// more is not checked, so that the rule can still be changed.
			bad[FieldRepositories] = fmt.Sprintf(
				"You cannot change this notification, because PullCue cannot find %s, which it names now, or you cannot read it on GitHub.",
				joinOr(missing))
		} else {
			for _, c := range now {
				r.Repositories = append(r.Repositories, records.RuleRepository{
					ID: records.RepositoryID(c.Repository.ID), Name: c.Repository.FullName})
			}
			if team != nil {
				if msg := noTeams(now); msg != "" {
					bad[FieldTeam] = msg
				} else {
					t, ok, err := s.seeTeam(ctx, people, now[0], *team, accounts, old)
					if err != nil {
						return records.Rule{}, fmt.Errorf("checking the team %s: %w", team, err)
					}
					if msg := teamOrg(*team, t, ok, now); msg != "" {
						bad[FieldTeam] = msg
					} else {
						r.Team = &records.RuleTeam{ID: records.TeamID(t.ID), Name: t.Org + "/" + t.Slug}
					}
				}
			}
		}
	}
	asking.Wait()
	if !canPost {
		bad[FieldNone] = msgNoPost
	}
	if len(bad) > 0 {
		return records.Rule{}, &Refusal{Reason: ReasonCheck, Fields: bad}
	}
	return r, nil
}

// seeTeam reads the team a rule is to name, as the user may see it. A secret
// team is seen only by its members, so for anyone else it is as if there
// were no such team, and the form does not tell them that it exists. A secret
// team that the rule names already, by the name it has now, is seen by anyone who
// may change the rule, since the rule shows it to them.
//
// A team that is still written as the rule was saved with it is read by its
// stored ID, in the organisation that owns repo, one of the rule's repositories.
// So the rule keeps its team when the team or the organisation has been renamed.
// Any other is read by its name. If a secret team that the rule keeps has been
// renamed, someone who is not in it does not learn the new name: they get the team
// with the name that the rule was saved with.
func (s *Service) seeTeam(ctx context.Context, people *githubapp.People, repo access.Result, team access.Repo, accounts []githubapp.Account, old *records.Rule) (githubapp.Team, bool, error) {
	installation := repo.Installation
	kept := old != nil && old.Team != nil && strings.EqualFold(old.Team.Name, team.String())
	var t githubapp.Team
	var ok bool
	var err error
	if kept {
		t, ok, err = s.github.TeamByID(ctx, installation, repo.Repository.Owner.ID, int64(old.Team.ID))
	} else {
		t, ok, err = s.github.Team(ctx, installation, team.Owner, team.Name)
	}
	if err != nil || !ok || !t.Secret {
		return t, ok, err
	}
	var shown string
	if old != nil && old.Team != nil && old.Team.ID == records.TeamID(t.ID) {
		_, shown, _ = strings.Cut(old.Team.Name, "/")
	}
	if strings.EqualFold(shown, t.Slug) {
		return t, true, nil
	}
	for _, a := range accounts {
		member, err := people.IsTeamMember(ctx, installation, t.Org, t.Slug, a)
		if err != nil {
			return githubapp.Team{}, false, err
		}
		if member {
			return t, true, nil
		}
	}
	if kept {
		t.Slug = shown
		return t, true, nil
	}
	return githubapp.Team{}, false, nil
}

// missingNow says what is wrong with the repositories a rule is to name, or
// "" if the user can read every one. A repository the rule already named that
// no installation covers any more gets a message of its own, saying to remove
// it. Any other gets the one message for a repository that cannot be used.
func missingNow(now []access.Result, old *records.Rule) string {
	var gone, missing []string
	for _, c := range now {
		switch {
		case c.Readable:
		case c.Uncovered && old != nil && slices.ContainsFunc(old.Repositories, func(r records.RuleRepository) bool {
			return strings.EqualFold(r.Name, c.Asked.String())
		}):
			gone = append(gone, c.Asked.String())
		default:
			missing = append(missing, c.Asked.String())
		}
	}
	var msgs []string
	switch len(gone) {
	case 0:
	case 1:
		msgs = append(msgs, gone[0]+" is no longer available to PullCue. Remove it from the notification.")
	default:
		msgs = append(msgs, joinAnd(gone)+" are no longer available to PullCue. Remove them from the notification.")
	}
	if len(missing) > 0 {
		msgs = append(msgs, fmt.Sprintf(
			"PullCue cannot find %s. Check the name, that PullCue is installed on it, and that you can read it on GitHub.",
			joinOr(missing)))
	}
	return strings.Join(msgs, " ")
}

// noTeams says so if a repository belongs to a personal account, which has no
// teams.
func noTeams(repos []access.Result) string {
	for _, c := range repos {
		if c.Repository.Owner.Type == "User" {
			return fmt.Sprintf("%s belongs to a personal account, which has no teams. Leave the team empty.", c.Repository.FullName)
		}
	}
	return ""
}

// teamOrg checks that a team was found and can be requested on every repository:
// its organisation owns each of them. asked is the team as the user wrote it.
// For one that was not found, only the name of its organisation is known. If a
// repository has another owner, that is the likely reason, and is what is said.
func teamOrg(asked access.Repo, team githubapp.Team, found bool, repos []access.Result) string {
	org := asked.Owner
	if found {
		org = team.Org
	}
	var others []string
	for _, c := range repos {
		owner := c.Repository.Owner
		if found && owner.ID != team.OrgID || !found && !strings.EqualFold(owner.Login, org) {
			others = append(others, c.Repository.FullName)
		}
	}
	if len(others) > 0 {
		return fmt.Sprintf("The team must be in the same organisation as the repositories. It is in %s, which does not own %s.",
			org, joinOr(others))
	}
	if !found {
		return fmt.Sprintf("PullCue cannot find the team %s.", asked)
	}
	return ""
}

// parseRepos reads a comma-separated list of repositories in org. msg says
// what is wrong with it, if anything.
func parseRepos(org, s string) (repos []access.Repo, msg string) {
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, msg := parseName(org, part, "repository")
		if msg != "" {
			return nil, msg
		}
		if slices.ContainsFunc(repos, func(x access.Repo) bool { return strings.EqualFold(x.String(), n.String()) }) {
			return nil, fmt.Sprintf("%s is named twice.", n.Name)
		}
		repos = append(repos, n)
	}
	if len(repos) == 0 {
		return nil, "Name at least one repository."
	}
	return repos, ""
}

// parseName reads the name of a repository or team, what, in org: the name
// alone, or org/name. msg says what is wrong with it, if anything.
func parseName(org, s, what string) (n access.Repo, msg string) {
	name := s
	if owner, rest, ok := strings.Cut(s, "/"); ok {
		if !strings.EqualFold(owner, org) {
			return access.Repo{}, fmt.Sprintf("%s is not in %s. A notification can only name one organisation's repositories and team. Add another notification for %s.",
				s, org, owner)
		}
		name = rest
	}
	if name == "" || strings.ContainsAny(name, "/ \t\r\n") {
		return access.Repo{}, fmt.Sprintf("%q is not a %s name.", s, what)
	}
	return access.Repo{Owner: org, Name: name}, ""
}

// parseLabels reads a comma-separated list of labels, leaving out blanks and
// repeats, which are found without regard to case.
func parseLabels(s string) []string {
	out := []string{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" && !hasLabel(out, part) {
			out = append(out, part)
		}
	}
	return out
}

// notInID reports whether a chat platform's ID cannot have the character. An ID that
// comes with a form is whatever was sent.
func notInID(r rune) bool {
	return (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
}

// nameList lists the values a field may have.
func nameList[T ~string](values []T) string {
	names := make([]string, len(values))
	for i, v := range values {
		names[i] = string(v)
	}
	return joinWith(names, "or")
}

func joinAnd(s []string) string { return joinWith(s, "and") }
func joinOr(s []string) string  { return joinWith(s, "or") }

func joinWith(s []string, word string) string {
	switch len(s) {
	case 0:
		return ""
	case 1:
		return s[0]
	}
	return strings.Join(s[:len(s)-1], ", ") + " " + word + " " + s[len(s)-1]
}
