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

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
)

// SaveLimit is how long adding, changing or deleting a rule may take, checks
// included. Slack waits 3 seconds for the answer to a form.
const SaveLimit = 2500 * time.Millisecond

// postCheckLimit is how long asking the chat platform whether Pull Cue can
// post in a channel may take. The answer is wanted inside Slack's 3 seconds
// for a command, a button or a form.
const postCheckLimit = time.Second

// GitHub is what the service asks GitHub to check a rule.
type GitHub interface {
	// RepositoryInstallation finds the app's installation that covers a
	// repository, asking as the app. ok is false if none does.
	RepositoryInstallation(ctx context.Context, owner, name string) (inst githubapp.Installation, ok bool, err error)
	// RepositoryInstallationByID does the same for a repository named by its
	// ID.
	RepositoryInstallationByID(ctx context.Context, id int64) (inst githubapp.Installation, ok bool, err error)
	// Repository reads a repository as an installation. ok is false if it is
	// not found.
	Repository(ctx context.Context, installation int64, owner, name string) (repo githubapp.Repository, ok bool, err error)
	// RepositoryByID does the same for a repository named by its ID.
	RepositoryByID(ctx context.Context, installation int64, id int64) (repo githubapp.Repository, ok bool, err error)
	// Permission gives login's permission on a repository, asking as an
	// installation.
	Permission(ctx context.Context, installation int64, owner, name, login string) (string, error)
	// Team reads a team by its organization and slug, asking as an
	// installation. ok is false if there is no such team.
	Team(ctx context.Context, installation int64, org, slug string) (team githubapp.Team, ok bool, err error)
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
	// Org is the organization, or personal account, that owns the rule's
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
	// The follow-up modes. Empty means none.
	OnApproval records.Mode
	OnMerge    records.Mode
	OnClose    records.Mode
}

// EditOf gives a stored rule as a user would write it, with the names it was
// saved with, for a form that changes it. Its organization is the first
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
		OnApproval:    r.OnApproval,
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
	FieldOnApproval    Field = "notify_on_approval"
	FieldOnMerge       Field = "notify_on_merge"
	FieldOnClose       Field = "notify_on_close"
)

// Fields are the fields in the order a form shows them, the rule as a whole
// first.
var Fields = []Field{FieldNone, FieldOrg, FieldRepositories, FieldTeam, FieldRequireLabels, FieldExcludeLabels,
	FieldOnApproval, FieldOnMerge, FieldOnClose}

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

// refuse returns a refusal with one message.
func refuse(reason Reason, f Field, msg string) *Refusal {
	return &Refusal{Reason: reason, Fields: map[Field]string{f: msg}}
}

// The messages of refusals that do not depend on what was typed.
const (
	msgNotLinked = "Link your GitHub account first. Pull Cue needs it to check that you can read the rule's repositories."
	msgChanged   = "This rule was changed or deleted since you opened it. Open the list again to see it as it is now."
	msgTooSlow   = "Checking the repositories took too long. Try again, or name fewer repositories."
	msgNoPost    = "Pull Cue is not in this channel, so the rules here cannot post. Invite Pull Cue to the channel, then save again."
)

// Service lists, adds, changes and deletes channel rules, checking each one
// first.
type Service struct {
	db     *records.DB
	github GitHub
	dir    chat.Directory
	now    func() time.Time
	log    *slog.Logger
}

// Deps is what a Service is built from.
type Deps struct {
	Records   *records.DB
	GitHub    GitHub
	Directory chat.Directory
	Now       func() time.Time
	// Log is where a failed CanPost is reported. Nil discards it.
	Log *slog.Logger
}

// NewService returns a Service.
func NewService(d Deps) *Service {
	log := d.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{db: d.Records, github: d.GitHub, dir: d.Directory, now: d.Now, log: log}
}

// CanPost says whether Pull Cue can post in a channel, and so whether the
// channel's rules can post. If the chat platform cannot tell within
// postCheckLimit, the failure is logged and the answer is yes: Pull Cue then
// behaves as it would in a channel it is removed from after a rule is saved,
// where posts fail and are dropped, and nobody is told something false.
func (s *Service) CanPost(ctx context.Context, c chat.Channel) bool {
	ctx, cancel := context.WithTimeout(ctx, postCheckLimit)
	defer cancel()
	ok, err := s.dir.CanPost(ctx, c)
	if err != nil {
		s.log.Warn("could not check that Pull Cue is in a channel; going on as if it is", "channel", c.ID, "err", err)
		return true
	}
	return ok
}

// Organizations lists the organizations and personal accounts Pull Cue is
// installed on, which are those a rule can name, sorted by name.
func (s *Service) Organizations(ctx context.Context) ([]string, error) {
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
// fails a check is refused with a *Refusal.
func (s *Service) Add(ctx context.Context, user chat.User, e Edit) (records.Rule, error) {
	ctx, cancel := context.WithTimeout(ctx, SaveLimit)
	defer cancel()
	r, err := s.check(ctx, user, e, nil)
	if err != nil {
		return records.Rule{}, tooSlow(ctx, err)
	}
	saved, err := s.db.AddRule(ctx, r)
	return saved, tooSlow(ctx, err)
}

// Change checks a changed rule and saves it, if the rule is still as it was
// read. The user must be able to read the repositories it named before as
// well as after, except one it named before that no installation covers any
// more. A rule that fails a check, or has changed since it was read, is
// refused with a *Refusal.
func (s *Service) Change(ctx context.Context, user chat.User, e Edit) (records.Rule, error) {
	ctx, cancel := context.WithTimeout(ctx, SaveLimit)
	defer cancel()
	if len(e.Version) == 0 {
		return records.Rule{}, refuse(ReasonChanged, FieldNone, msgChanged)
	}
	old, found, err := s.db.Rule(ctx, e.Number)
	if err != nil {
		return records.Rule{}, tooSlow(ctx, err)
	}
	if !found || old.Version != e.Version {
		return records.Rule{}, refuse(ReasonChanged, FieldNone, msgChanged)
	}
	r, err := s.check(ctx, user, e, &old)
	if err != nil {
		return records.Rule{}, tooSlow(ctx, err)
	}
	r.Number, r.Version = old.Number, old.Version
	saved, err := s.db.PutRule(ctx, r)
	if errors.Is(err, records.ErrConflict) {
		return records.Rule{}, refuse(ReasonChanged, FieldNone, msgChanged)
	}
	return saved, tooSlow(ctx, err)
}

// Delete deletes a rule, if the user can read every repository it names
// that an installation still covers. Deleting a rule that is not there
// succeeds. A refusal is a *Refusal.
func (s *Service) Delete(ctx context.Context, user chat.User, number int) error {
	ctx, cancel := context.WithTimeout(ctx, SaveLimit)
	defer cancel()
	logins, err := s.logins(ctx, user)
	if err != nil {
		return tooSlow(ctx, err)
	}
	r, found, err := s.db.Rule(ctx, number)
	if err != nil || !found {
		return tooSlow(ctx, err)
	}
	checks := s.checkRepos(ctx, storedRepos(r), logins)
	if err := firstError(checks); err != nil {
		return tooSlow(ctx, err)
	}
	if bad := unreadable(covered(checks)); len(bad) > 0 {
		return refuse(ReasonCheck, FieldNone, fmt.Sprintf(
			"You cannot delete this rule, because Pull Cue cannot find %s, which it names, or you cannot read it on GitHub.",
			joinOr(bad)))
	}
	return tooSlow(ctx, s.db.DeleteRule(ctx, number))
}

// tooSlow turns running out of time into the refusal that says so.
func tooSlow(ctx context.Context, err error) error {
	if err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		var ref *Refusal
		if !errors.As(err, &ref) {
			return refuse(ReasonCheck, FieldRepositories, msgTooSlow)
		}
	}
	return err
}

// logins gives the GitHub logins a chat user has linked, or the refusal for
// a user with none.
func (s *Service) logins(ctx context.Context, user chat.User) ([]string, error) {
	links, err := s.db.LinksFor(ctx, user)
	if err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, refuse(ReasonNotLinked, FieldNone, msgNotLinked)
	}
	logins := make([]string, len(links))
	for i, l := range links {
		logins[i] = l.GitHubLogin
	}
	return logins, nil
}

// repoName is a repository as owner/name. id is set for one a stored rule
// names, which is then looked up by its ID, not its name, so that a rename,
// or another repository taking its name, changes nothing.
type repoName struct {
	owner, name string
	id          records.RepositoryID
}

func (n repoName) String() string { return n.owner + "/" + n.name }

func storedRepos(r records.Rule) []repoName {
	out := make([]repoName, 0, len(r.Repositories))
	for _, repo := range r.Repositories {
		owner, name, _ := strings.Cut(repo.Name, "/")
		out = append(out, repoName{owner: owner, name: name, id: repo.ID})
	}
	return out
}

// check runs every check on an edit and returns the rule to save, or a
// *Refusal naming each field at fault. old is the rule being changed, or nil
// for a new one.
func (s *Service) check(ctx context.Context, user chat.User, e Edit, old *records.Rule) (records.Rule, error) {
	logins, err := s.logins(ctx, user)
	if err != nil {
		return records.Rule{}, err
	}
	bad := map[Field]string{}
	r := records.Rule{
		Channel: e.Channel,
		SavedBy: user,
		SavedAt: s.now(),
	}
	if old != nil {
		r.Channel = old.Channel
	}
	// Whether Pull Cue is in the channel is asked while GitHub is.
	var canPost bool
	var asking sync.WaitGroup
	asking.Go(func() { canPost = s.CanPost(ctx, r.Channel) })
	defer asking.Wait()

	// The repositories and team are names in the organization, so they are
	// read only once it is known.
	var repos []repoName
	var team *repoName
	org := strings.TrimSpace(e.Org)
	if org == "" || strings.ContainsAny(org, "/ \t\r\n") {
		bad[FieldOrg] = "Choose the organization that owns the repositories."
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
	for _, m := range []struct {
		field Field
		in    records.Mode
		out   *records.Mode
	}{
		{FieldOnApproval, e.OnApproval, &r.OnApproval},
		{FieldOnMerge, e.OnMerge, &r.OnMerge},
		{FieldOnClose, e.OnClose, &r.OnClose},
	} {
		mode := m.in
		if mode == "" {
			mode = records.ModeNone
		}
		if !slices.Contains(records.Modes, mode) {
			bad[m.field] = "Choose one of " + modeList() + "."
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
		var formerly []repoName
		if old != nil {
			for _, n := range storedRepos(*old) {
				i := slices.IndexFunc(repos, func(x repoName) bool { return strings.EqualFold(x.String(), n.String()) })
				if i < 0 {
					formerly = append(formerly, n)
				} else {
					toCheck[i].id = n.id
				}
			}
			toCheck = append(toCheck, formerly...)
		}
		checks := s.checkRepos(ctx, toCheck, logins)
		if err := firstError(checks); err != nil {
			return records.Rule{}, err
		}
		now, before := checks[:len(repos)], checks[len(repos):]
		if msg := missingNow(now, old); msg != "" {
			bad[FieldRepositories] = msg
		} else if missing := unreadable(covered(before)); len(missing) > 0 {
			bad[FieldRepositories] = fmt.Sprintf(
				"You cannot change this rule, because Pull Cue cannot find %s, which it names now, or you cannot read it on GitHub.",
				joinOr(missing))
		} else {
			for _, c := range now {
				r.Repositories = append(r.Repositories, records.RuleRepository{
					ID: records.RepositoryID(c.repo.ID), Name: c.repo.FullName})
			}
			if team != nil {
				if msg := teamOrg(*team, now); msg != "" {
					bad[FieldTeam] = msg
				} else {
					t, ok, err := s.github.Team(ctx, now[0].installation, team.owner, team.name)
					if err != nil {
						return records.Rule{}, err
					}
					if !ok {
						bad[FieldTeam] = fmt.Sprintf("Pull Cue cannot find the team %s.", team)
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

// missingNow says what is wrong with the repositories a rule is to name, or
// "" if the user can read every one. A repository the rule already named that
// no installation covers any more gets a message of its own, saying to remove
// it. Any other gets the one message for a repository that cannot be used.
func missingNow(now []repoCheck, old *records.Rule) string {
	var gone, missing []string
	for _, c := range now {
		switch {
		case c.readable:
		case c.uncovered && old != nil && slices.ContainsFunc(old.Repositories, func(r records.RuleRepository) bool {
			return strings.EqualFold(r.Name, c.asked.String())
		}):
			gone = append(gone, c.asked.String())
		default:
			missing = append(missing, c.asked.String())
		}
	}
	var msgs []string
	switch len(gone) {
	case 0:
	case 1:
		msgs = append(msgs, gone[0]+" is no longer available to Pull Cue. Remove it from the rule.")
	default:
		msgs = append(msgs, joinAnd(gone)+" are no longer available to Pull Cue. Remove them from the rule.")
	}
	if len(missing) > 0 {
		msgs = append(msgs, fmt.Sprintf(
			"Pull Cue cannot find %s. Check the name, that Pull Cue is installed on it, and that you can read it on GitHub.",
			joinOr(missing)))
	}
	return strings.Join(msgs, " ")
}

// teamOrg checks that a team can be requested on every repository: each is
// owned by the team's organization, and not by a personal account.
func teamOrg(team repoName, repos []repoCheck) string {
	for _, c := range repos {
		if c.repo.Owner.Type == "User" {
			return fmt.Sprintf("%s belongs to a personal account, which has no teams. Leave the team empty.", c.repo.FullName)
		}
	}
	var others []string
	for _, c := range repos {
		if !strings.EqualFold(c.repo.Owner.Login, team.owner) {
			others = append(others, c.repo.FullName)
		}
	}
	if len(others) > 0 {
		return fmt.Sprintf("The team must be in the same organization as the repositories. It is in %s, which does not own %s.",
			team.owner, joinOr(others))
	}
	return ""
}

// parseRepos reads a comma-separated list of repositories in org. msg says
// what is wrong with it, if anything.
func parseRepos(org, s string) (repos []repoName, msg string) {
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, msg := parseName(org, part, "repository")
		if msg != "" {
			return nil, msg
		}
		if slices.ContainsFunc(repos, func(x repoName) bool { return strings.EqualFold(x.String(), n.String()) }) {
			return nil, fmt.Sprintf("%s is named twice.", n.name)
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
func parseName(org, s, what string) (n repoName, msg string) {
	name := s
	if owner, rest, ok := strings.Cut(s, "/"); ok {
		if !strings.EqualFold(owner, org) {
			return repoName{}, fmt.Sprintf("%s is not in %s. A rule names one organization's repositories and team; add another rule for %s.",
				s, org, owner)
		}
		name = rest
	}
	if name == "" || strings.ContainsAny(name, "/ \t\r\n") {
		return repoName{}, fmt.Sprintf("%q is not a %s name.", s, what)
	}
	return repoName{owner: org, name: name}, ""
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

func modeList() string {
	names := make([]string, len(records.Modes))
	for i, m := range records.Modes {
		names[i] = string(m)
	}
	return joinWith(names, "or")
}

// repoCheck is what GitHub said about one repository.
type repoCheck struct {
	asked        repoName
	installation int64
	repo         githubapp.Repository
	// readable is true if the app covers the repository, it is the one a
	// stored rule names, and one of the user's accounts can read it.
	readable bool
	// uncovered is true only if GitHub answered that no installation covers
	// the repository, or that the installation that covered it no longer
	// finds it: the repository was deleted or left the installation. It is
	// never set for a repository an installation covers, whoever can read it,
	// nor when GitHub could not be asked.
	uncovered bool
	err       error
}

// checkRepos checks every repository at the same time, and returns the
// results in the order asked.
func (s *Service) checkRepos(ctx context.Context, repos []repoName, logins []string) []repoCheck {
	out := make([]repoCheck, len(repos))
	var wg sync.WaitGroup
	for i, n := range repos {
		wg.Go(func() { out[i] = s.checkRepo(ctx, n, logins) })
	}
	wg.Wait()
	return out
}

// checkRepo finds the installation that covers a repository, reads it as that
// installation, and asks for each of the user's accounts in turn whether it
// can read it. A repository a stored rule names is found by its ID.
func (s *Service) checkRepo(ctx context.Context, n repoName, logins []string) repoCheck {
	c := repoCheck{asked: n}
	var inst githubapp.Installation
	var ok bool
	var err error
	if n.id != 0 {
		inst, ok, err = s.github.RepositoryInstallationByID(ctx, int64(n.id))
	} else {
		inst, ok, err = s.github.RepositoryInstallation(ctx, n.owner, n.name)
	}
	if err != nil {
		c.err = err
		return c
	}
	if !ok {
		c.uncovered = true
		return c
	}
	c.installation = inst.ID
	var repo githubapp.Repository
	if n.id != 0 {
		repo, ok, err = s.github.RepositoryByID(ctx, inst.ID, int64(n.id))
	} else {
		repo, ok, err = s.github.Repository(ctx, inst.ID, n.owner, n.name)
	}
	if err != nil {
		c.err = err
		return c
	}
	if !ok {
		c.uncovered = true
		return c
	}
	c.repo = repo
	if n.id != 0 && records.RepositoryID(repo.ID) != n.id {
		return c
	}
	owner, name, _ := strings.Cut(repo.FullName, "/")
	for _, login := range logins {
		perm, err := s.github.Permission(ctx, inst.ID, owner, name, login)
		if githubapp.IsNotFound(err) {
			continue
		}
		if err != nil {
			c.err = err
			return c
		}
		if perm != "" && perm != githubapp.PermissionNone {
			c.readable = true
			return c
		}
	}
	return c
}

func firstError(checks []repoCheck) error {
	for _, c := range checks {
		if c.err != nil {
			return fmt.Errorf("checking %s: %w", c.asked, c.err)
		}
	}
	return nil
}

// unreadable names the repositories that were not found, are not covered,
// or that none of the user's accounts can read. These are one case, so that
// a refusal does not tell whether a private repository exists.
func unreadable(checks []repoCheck) []string {
	var out []string
	for _, c := range checks {
		if !c.readable {
			out = append(out, c.asked.String())
		}
	}
	return out
}

// covered leaves out the repositories that no installation covers any more.
// Their access is not checked for a stored rule, so that a rule naming a
// repository that was deleted or left the installation can still be changed
// or deleted.
func covered(checks []repoCheck) []repoCheck {
	var out []repoCheck
	for _, c := range checks {
		if !c.uncovered {
			out = append(out, c)
		}
	}
	return out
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
