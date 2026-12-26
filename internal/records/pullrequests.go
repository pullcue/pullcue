package records

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

// ErrConflict means a record changed, or was created or deleted, after it
// was read. Read it again and start over.
var ErrConflict = store.ErrConflict

// PRState is whether a pull request is open, closed without merging, or
// merged.
type PRState string

// The states of a pull request.
const (
	PROpen   PRState = "open"
	PRClosed PRState = "closed"
	PRMerged PRState = "merged"
)

// ApprovalState is where an approval of a pull request stands.
type ApprovalState string

// The states of an approval.
const (
	// ApprovalNone is an approval that has not been given.
	ApprovalNone ApprovalState = ""
	// ApprovalGiven is an approval that stands.
	ApprovalGiven ApprovalState = "given"
	// ApprovalGone is an approval that was given and no longer stands, while
	// nothing asks for another, for example because the pull request is a
	// draft.
	ApprovalGone ApprovalState = "gone"
	// ApprovalNeededAgain is an approval that was given, no longer stands and
	// has to be given again.
	ApprovalNeededAgain ApprovalState = "needed_again"
)

// Approval is where the approval of one team stands, or that of the pull
// request as a whole.
type Approval struct {
	// Team is the team whose approval it is. Zero is the pull request as a
	// whole: every review it needs.
	Team  TeamID        `json:"team"`
	State ApprovalState `json:"state"`
	// Seq counts the times the approval has been given.
	Seq int `json:"seq"`
	// Reviewers are the logins of the people who have reviewed for the team,
	// sorted.
	Reviewers []string `json:"reviewers,omitempty"`
	// Approvers are the logins to name for a team's approval that stands, in
	// GitHub's order. It is empty for one that does not stand, for one that
	// nobody is known to have given for the team, and for the pull request as a
	// whole, whose approvers PullRequest.Approvers holds.
	Approvers []string `json:"approvers,omitempty"`
}

// PullRequest is PullCue's record of a pull request, as last read from
// GitHub, with what PullCue has worked out from it.
//
// A record read with DB.PR remembers its version and expiry, so a copy that
// is changed and passed to SavePR is a versioned write that keeps the expiry.
type PullRequest struct {
	Ref PRRef
	// Repository is the repository's name as owner/name, when last read.
	Repository string
	Title      string
	URL        string
	BaseBranch string
	// AuthorID is zero if the author's account has been deleted.
	AuthorID    GitHubUserID
	AuthorLogin string
	State       PRState
	Draft       bool
	HeadSHA     string
	// MergeSHA and MergedAt are set once the pull request has merged, and
	// ClosedAt once it has closed or merged.
	MergeSHA string
	MergedAt time.Time
	ClosedAt time.Time
	// Labels are sorted.
	Labels []string
	// ReviewRequests counts the outstanding review requests, of teams and of
	// people.
	ReviewRequests int
	// Teams holds every team ever requested as a reviewer, sorted.
	Teams []TeamID
	// Approved is whether the pull request has every review it needs and is
	// not a draft.
	Approved bool
	// ApprovalSeq counts the times Approved has changed to true.
	ApprovalSeq int
	// Approvers are the logins whose latest review approves.
	Approvers []string
	// ApprovingReviews are the IDs of the reviews that approve, of those that
	// are a reviewer's latest, sorted.
	ApprovingReviews []string
	// Approvals holds each team that has reviewed the pull request, and the
	// pull request as a whole once it has had every review it needs, in the
	// order of the teams' IDs.
	Approvals []Approval
	// ChangeRequests are the IDs of the reviews that request changes, of
	// those that are a reviewer's latest, sorted.
	ChangeRequests []string
	// ChangesHead is the head commit the last round of requested changes
	// started on. A review that requests changes starts a round if no such
	// review was outstanding or the head commit has moved since the last round
	// started, and otherwise belongs to the last.
	ChangesHead string
	// ChangesTold are the logins of the reviewers whose requests in that round
	// the author has been told about, in the order they were told.
	ChangesTold []string

	// Round counts the rounds of requested changes.
	Round int
	// Requests holds, for each reviewer whose latest review requests changes,
	// that review, in the order of the reviewers' names.
	Requests []ChangeRequest
	// Channels holds each channel that a rule has matched the pull request
	// for, in the order they were first matched.
	Channels []PRChannel
	// Checks are the checks that had failed when the pull request was last read
	// with its checks.
	Checks HeadChecks
	// Runs are the workflow runs that failed on the merge commit.
	Runs []FailedRun
	// Description is the start of the pull request's description, as plain
	// text, and DescriptionCut whether there is more of it.
	Description    string
	DescriptionCut bool
	// AuthorURL and AuthorAvatar are the author's page and picture on GitHub.
	AuthorURL    string
	AuthorAvatar string

	// Life is a random value given when the record is created. Entries and
	// shown records carry it, which tells what was made for an earlier record
	// of the same pull request apart.
	Life string
	// Saved is when the record last changed, to the millisecond. It only goes
	// forward, whatever the clock says.
	Saved time.Time
	// Owed are the entries decided when the record last changed, until they are
	// in the queue.
	Owed []Entry
	// Look are the commits whose kept failures are still to be looked up: a new
	// head commit, and the merge commit of a pull request that has merged.
	Look []string

	version store.Version
	expires time.Time
}

// ChangeRequest is a review that requests changes, and that is its reviewer's
// latest.
type ChangeRequest struct {
	// Login is empty if the reviewer's account has been deleted.
	Login string `json:"login,omitempty"`
	// Review is GitHub's ID for the review, and URL its page.
	Review string `json:"review"`
	URL    string `json:"url,omitempty"`
}

// Reviewer names the reviewer for an entry and its event key: by their login or,
// since deleted accounts cannot be told apart, by their review.
func (c ChangeRequest) Reviewer() string {
	if c.Login == "" {
		return c.Review
	}
	return c.Login
}

// PRChannel is a channel that a rule has matched a pull request for.
type PRChannel struct {
	Delivery DeliveryName `json:"delivery"`
	Channel  string       `json:"channel"`
	// Rule is the number of the rule that decides the post and its follow-ups.
	Rule int `json:"rule"`
	// Matched is whether that rule matched when the rules were last tested. A
	// rule that waits for labels does not match until its wait is over.
	Matched bool `json:"matched"`
	// Queued is when an entry was last queued for the channel.
	Queued time.Time `json:"queued,omitzero"`
}

// HeadChecks are the checks that had failed on a head commit.
type HeadChecks struct {
	Head   string        `json:"head"`
	Failed []FailedCheck `json:"failed"`
}

// FailedCheck is a check run or commit status that failed.
type FailedCheck struct {
	// Name is the check run's name or the status's context.
	Name string `json:"name"`
	// Result is GitHub's, such as FAILURE or TIMED_OUT.
	Result string `json:"result"`
	// Required is whether the base branch requires the check.
	Required bool `json:"required,omitempty"`
	// URL is the check's page. It may be empty.
	URL string `json:"url,omitempty"`
}

// FailedRun is a workflow run that failed.
type FailedRun struct {
	ID       int64  `json:"run"`
	Workflow string `json:"workflow"`
	Branch   string `json:"branch"`
	Commit   string `json:"commit,omitempty"`
	URL      string `json:"url,omitempty"`
	// StartedAt is when the run, or its latest attempt, started. A pull
	// request's record leaves it out: it holds only runs that started in time.
	StartedAt time.Time `json:"started_at,omitzero"`
}

// prDoc is a pull request as stored.
type prDoc struct {
	Installation   InstallationID `json:"installation_id"`
	RepositoryID   RepositoryID   `json:"repository_id"`
	Number         int            `json:"number"`
	Repository     string         `json:"repository"`
	Title          string         `json:"title"`
	URL            string         `json:"url"`
	BaseBranch     string         `json:"base_branch"`
	AuthorID       GitHubUserID   `json:"author_id"`
	AuthorLogin    string         `json:"author_login"`
	State          PRState        `json:"state"`
	Draft          bool           `json:"draft"`
	HeadSHA        string         `json:"head_sha"`
	MergeSHA       string         `json:"merge_sha,omitempty"`
	MergedAt       *time.Time     `json:"merged_at,omitempty"`
	ClosedAt       *time.Time     `json:"closed_at,omitempty"`
	Labels         []string       `json:"labels"`
	ReviewRequests int            `json:"review_requests"`
	Teams          []TeamID       `json:"teams"`
	Approved       bool           `json:"approved"`
	ApprovalSeq    int            `json:"approval_seq"`
	Approvers      []string       `json:"approvers"`
	Approving      []string       `json:"approving_reviews,omitempty"`
	Approvals      []Approval     `json:"approvals,omitempty"`
	ChangeRequests []string       `json:"change_requests"`
	ChangesHead    string         `json:"changes_head,omitempty"`
	ChangesTold    []string       `json:"changes_told,omitempty"`

	Round          int             `json:"round,omitempty"`
	Requests       []ChangeRequest `json:"requests,omitempty"`
	Channels       []PRChannel     `json:"channels,omitempty"`
	Checks         *HeadChecks     `json:"checks,omitempty"`
	Runs           []FailedRun     `json:"runs,omitempty"`
	Description    string          `json:"description,omitempty"`
	DescriptionCut bool            `json:"description_cut,omitempty"`
	AuthorURL      string          `json:"author_url,omitempty"`
	AuthorAvatar   string          `json:"author_avatar,omitempty"`
	Life           string          `json:"life,omitempty"`
	Saved          time.Time       `json:"saved,omitzero"`
	Owed           []owedDoc       `json:"owed,omitempty"`
	Look           []string        `json:"look,omitempty"`
}

// Expires is when the record may be removed, as it was read or saved. Zero
// means it is kept.
func (p PullRequest) Expires() time.Time { return p.expires }

// ExpiringAt returns the record with the time it may be removed, or with zero,
// as one that is kept. SavePR writes it.
func (p PullRequest) ExpiringAt(t time.Time) PullRequest {
	p.expires = t
	return p
}

// Same reports whether two records would be stored alike, with the same expiry.
func (p PullRequest) Same(q PullRequest) bool {
	a, aerr := json.Marshal(p.doc())
	b, berr := json.Marshal(q.doc())
	return aerr == nil && berr == nil && bytes.Equal(a, b) && p.expires.Equal(q.expires)
}

// Approval is where the approval of a team stands, or, with zero, that of the
// pull request as a whole.
func (p PullRequest) Approval(team TeamID) Approval {
	for _, a := range p.Approvals {
		if a.Team == team {
			return a
		}
	}
	return Approval{Team: team}
}

// LabelsMatch reports whether every label in require is on the pull request
// and none in exclude. Labels compare without regard to case. Channel rules
// and personal notifications both filter by labels this way.
func (p PullRequest) LabelsMatch(require, exclude []string) bool {
	for _, l := range require {
		if !p.hasLabel(l) {
			return false
		}
	}
	for _, l := range exclude {
		if p.hasLabel(l) {
			return false
		}
	}
	return true
}

func (p PullRequest) hasLabel(l string) bool {
	return slices.ContainsFunc(p.Labels, func(x string) bool { return strings.EqualFold(x, l) })
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func timeVal(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

func (p PullRequest) doc() prDoc {
	d := prDoc{
		Installation:   p.Ref.Installation,
		RepositoryID:   p.Ref.Repository,
		Number:         p.Ref.Number,
		Repository:     p.Repository,
		Title:          p.Title,
		URL:            p.URL,
		BaseBranch:     p.BaseBranch,
		AuthorID:       p.AuthorID,
		AuthorLogin:    p.AuthorLogin,
		State:          p.State,
		Draft:          p.Draft,
		HeadSHA:        p.HeadSHA,
		MergeSHA:       p.MergeSHA,
		MergedAt:       timePtr(p.MergedAt),
		ClosedAt:       timePtr(p.ClosedAt),
		Labels:         nonNil(p.Labels),
		ReviewRequests: p.ReviewRequests,
		Teams:          nonNil(p.Teams),
		Approved:       p.Approved,
		ApprovalSeq:    p.ApprovalSeq,
		Approvers:      nonNil(p.Approvers),
		Approving:      p.ApprovingReviews,
		Approvals:      p.Approvals,
		ChangeRequests: nonNil(p.ChangeRequests),
		ChangesHead:    p.ChangesHead,
		ChangesTold:    p.ChangesTold,

		Round:          p.Round,
		Requests:       p.Requests,
		Channels:       p.Channels,
		Runs:           p.Runs,
		Description:    p.Description,
		DescriptionCut: p.DescriptionCut,
		AuthorURL:      p.AuthorURL,
		AuthorAvatar:   p.AuthorAvatar,
		Life:           p.Life,
		Saved:          p.Saved.UTC(),
		Look:           p.Look,
	}
	if p.Checks.Head != "" {
		d.Checks = &HeadChecks{Head: p.Checks.Head, Failed: nonNil(p.Checks.Failed)}
	}
	for _, e := range p.Owed {
		d.Owed = append(d.Owed, owedDoc{Delivery: e.Delivery, Destination: e.Destination, Saved: e.Saved.UTC(), N: e.N, entryDoc: e.doc()})
	}
	return d
}

func (d prDoc) pullRequest() PullRequest {
	p := PullRequest{
		Ref:            PRRef{Installation: d.Installation, Repository: d.RepositoryID, Number: d.Number},
		Repository:     d.Repository,
		Title:          d.Title,
		URL:            d.URL,
		BaseBranch:     d.BaseBranch,
		AuthorID:       d.AuthorID,
		AuthorLogin:    d.AuthorLogin,
		State:          d.State,
		Draft:          d.Draft,
		HeadSHA:        d.HeadSHA,
		MergeSHA:       d.MergeSHA,
		MergedAt:       timeVal(d.MergedAt),
		ClosedAt:       timeVal(d.ClosedAt),
		Labels:         nonNil(d.Labels),
		ReviewRequests: d.ReviewRequests,
		Teams:          nonNil(d.Teams),
		Approved:       d.Approved,
		ApprovalSeq:    d.ApprovalSeq,
		Approvers:      nonNil(d.Approvers),
		Approvals:      d.Approvals,

		ApprovingReviews: nonNil(d.Approving),
		ChangeRequests:   nonNil(d.ChangeRequests),
		ChangesHead:      d.ChangesHead,
		ChangesTold:      d.ChangesTold,

		Round:          d.Round,
		Requests:       d.Requests,
		Channels:       d.Channels,
		Runs:           d.Runs,
		Description:    d.Description,
		DescriptionCut: d.DescriptionCut,
		AuthorURL:      d.AuthorURL,
		AuthorAvatar:   d.AuthorAvatar,
		Life:           d.Life,
		Saved:          d.Saved,
		Look:           d.Look,
	}
	if d.Checks != nil {
		p.Checks = *d.Checks
	}
	for _, o := range d.Owed {
		p.Owed = append(p.Owed, o.entry(QueuePlace{Delivery: o.Delivery, Destination: o.Destination, Saved: o.Saved, PR: p.Ref, N: o.N}))
	}
	return p
}

// nonNil gives an empty slice for nil, so a record reads back as it was
// written.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// The prefixes of the records about pull requests. Each is followed by the
// installation and the repository.
const (
	prsPrefix   = "prs/"
	headsPrefix = "heads/"
	mergePrefix = "merges/"
	postsPrefix = "posts/"
	sentPrefix  = "sent/"
)

// prKinds are the prefixes of everything stored about a pull request, in the
// order they are deleted: pointers last. What its destinations have been shown is
// apart from them, because it carries no expiry: see Sweep.
var prKinds = []string{prsPrefix, postsPrefix, sentPrefix, headsPrefix, mergePrefix}

func installationPart(inst InstallationID) string { return inst.String() + "/" }

func repoPart(inst InstallationID, repo RepositoryID) string {
	return installationPart(inst) + repo.String() + "/"
}

func prPart(ref PRRef) string {
	return repoPart(ref.Installation, ref.Repository) + strconv.Itoa(ref.Number)
}

func prKey(ref PRRef) string { return prsPrefix + prPart(ref) }

func headKey(ref PRRef, sha string) string {
	return headsPrefix + repoPart(ref.Installation, ref.Repository) + segment(sha) + "/" + strconv.Itoa(ref.Number)
}

func headCommitPrefix(inst InstallationID, repo RepositoryID, sha string) string {
	return headsPrefix + repoPart(inst, repo) + segment(sha) + "/"
}

func mergeKey(inst InstallationID, repo RepositoryID, sha string) string {
	return mergePrefix + repoPart(inst, repo) + segment(sha)
}

// PR reads the record of a pull request. found is false if there is none.
func (db *DB) PR(ctx context.Context, ref PRRef) (pr PullRequest, found bool, err error) {
	key := prKey(ref)
	r, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return PullRequest{}, false, nil
	}
	if err != nil {
		return PullRequest{}, false, err
	}
	var d prDoc
	if err := decode(key, r, &d); err != nil {
		return PullRequest{}, false, err
	}
	pr = d.pullRequest()
	pr.version, pr.expires = r.Version, r.Expires
	return pr, true, nil
}

// SavePR writes the record of a pull request and returns it as stored. A
// record read with PR is written only if it has not changed since, and keeps
// its expiry. A record that was not read is created only if there is none.
// Either way, losing the race returns ErrConflict.
func (db *DB) SavePR(ctx context.Context, pr PullRequest) (PullRequest, error) {
	if pr.Ref.Installation <= 0 || pr.Ref.Repository <= 0 || pr.Ref.Number <= 0 {
		return PullRequest{}, errors.New("a pull request record needs an installation, a repository and a number")
	}
	rec, err := record(prKey(pr.Ref), pr.doc())
	if err != nil {
		return PullRequest{}, err
	}
	rec.Version, rec.Expires = pr.version, pr.expires
	v, err := db.save(ctx, rec)
	if err != nil {
		return PullRequest{}, err
	}
	pr.version = v
	return pr, nil
}

// PutHead writes the pointer from a pull request's head commit to the pull
// request, unless it is already there. A pointer already there is left as it
// is, so that one written by a webhook that is still working cannot clear
// the expiry another webhook has just given it on closing the pull request.
func (db *DB) PutHead(ctx context.Context, ref PRRef, sha string) error {
	if sha == "" {
		return errors.New("a head pointer needs a commit")
	}
	return db.createIfAbsent(ctx, headKey(ref, sha), emptyValue, time.Time{})
}

// DeleteHead removes the pointer from a commit to a pull request.
func (db *DB) DeleteHead(ctx context.Context, ref PRRef, sha string) error {
	if sha == "" {
		return nil
	}
	return db.s.Delete(ctx, headKey(ref, sha))
}

// PRsWithHead returns the pull requests in a repository whose head pointer
// names the commit, in key order.
func (db *DB) PRsWithHead(ctx context.Context, inst InstallationID, repo RepositoryID, sha string) ([]PRRef, error) {
	prefix := headCommitPrefix(inst, repo, sha)
	recs, err := db.s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var out []PRRef
	for _, r := range recs {
		n, err := strconv.Atoi(strings.TrimPrefix(r.Key, prefix))
		if err != nil {
			return nil, fmt.Errorf("the head pointer %q names no pull request", r.Key)
		}
		out = append(out, PRRef{Installation: inst, Repository: repo, Number: n})
	}
	return out, nil
}

// mergeDoc is a merge pointer as stored.
type mergeDoc struct {
	Number int `json:"number"`
}

// PutMerge writes the pointer from a pull request's merge commit to the pull
// request, unless it is already there, as PutHead does.
func (db *DB) PutMerge(ctx context.Context, ref PRRef, sha string) error {
	if sha == "" {
		return errors.New("a merge pointer needs a commit")
	}
	return db.createIfAbsent(ctx, mergeKey(ref.Installation, ref.Repository, sha), mergeDoc{Number: ref.Number}, time.Time{})
}

// MergedPR returns the pull request whose merge commit is sha. found is false
// if no merge pointer names the commit.
func (db *DB) MergedPR(ctx context.Context, inst InstallationID, repo RepositoryID, sha string) (ref PRRef, found bool, err error) {
	var d mergeDoc
	found, err = db.get(ctx, mergeKey(inst, repo, sha), &d)
	if err != nil || !found {
		return PRRef{}, found, err
	}
	return PRRef{Installation: inst, Repository: repo, Number: d.Number}, true, nil
}

// SetPRExpiry marks the record of a pull request, and everything stored for
// it, as removable after t. The pull request's own record is written last,
// so while it has no expiry, some of the rest may not have one either. Each
// record is written with the version it was read at, and ErrConflict means
// another write got in between.
func (db *DB) SetPRExpiry(ctx context.Context, ref PRRef, t time.Time) error {
	if t.IsZero() {
		return errors.New("an expiry needs a time")
	}
	return db.setPRExpiry(ctx, ref, t)
}

// ClearPRExpiry keeps the record of a pull request, and everything stored for
// it, until an expiry is set again. Like SetPRExpiry, it writes the pull
// request's own record last.
func (db *DB) ClearPRExpiry(ctx context.Context, ref PRRef) error {
	return db.setPRExpiry(ctx, ref, time.Time{})
}

func (db *DB) setPRExpiry(ctx context.Context, ref PRRef, t time.Time) error {
	keys, err := db.prKeys(ctx, ref)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := db.setExpiry(ctx, key, t); err != nil {
			return err
		}
	}
	return nil
}

// prKeys lists the keys of everything stored for a pull request, its record
// last. The record's expiry is how the engine tells whether the rest still
// needs it, so it changes only once the rest has.
func (db *DB) prKeys(ctx context.Context, ref PRRef) ([]string, error) {
	var keys []string
	for _, prefix := range []string{postsPrefix, sentPrefix} {
		recs, err := db.s.List(ctx, prefix+prPart(ref)+"/")
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			keys = append(keys, r.Key)
		}
	}
	heads, err := db.s.List(ctx, headsPrefix+repoPart(ref.Installation, ref.Repository))
	if err != nil {
		return nil, err
	}
	suffix := "/" + strconv.Itoa(ref.Number)
	for _, r := range heads {
		if strings.HasSuffix(r.Key, suffix) {
			keys = append(keys, r.Key)
		}
	}
	merges, err := db.s.List(ctx, mergePrefix+repoPart(ref.Installation, ref.Repository))
	if err != nil {
		return nil, err
	}
	for _, r := range merges {
		var d mergeDoc
		if err := decode(r.Key, r, &d); err != nil {
			return nil, err
		}
		if d.Number == ref.Number {
			keys = append(keys, r.Key)
		}
	}
	return append(keys, prKey(ref)), nil
}

// setExpiry gives the record with the key a new expiry and leaves its value
// as it is, with the version it read. A record that is not there is left
// alone. If another write gets in between, it returns ErrConflict, and the
// caller starts again from reading the pull request.
func (db *DB) setExpiry(ctx context.Context, key string, t time.Time) error {
	r, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.Expires.Equal(t) {
		return nil
	}
	r.Expires = t
	if _, err := db.s.Put(ctx, r); err != nil {
		return fmt.Errorf("setting the expiry of %q: %w", key, err)
	}
	return nil
}

// DeleteRepository deletes everything stored about the pull requests of a
// repository.
func (db *DB) DeleteRepository(ctx context.Context, inst InstallationID, repo RepositoryID) error {
	return db.deleteUnder(ctx, repoPart(inst, repo))
}

// DeleteInstallation deletes everything stored about the pull requests of an
// installation.
func (db *DB) DeleteInstallation(ctx context.Context, inst InstallationID) error {
	return db.deleteUnder(ctx, installationPart(inst))
}

// deleteUnder deletes every record about pull requests whose key goes on
// with part, each kind in turn and pointers last. What destinations have been
// shown is deleted before the pull requests' records, so that a failure part way
// leaves none that nothing leads to, and once more after them, for one written
// in between. From then on a worker that writes one finds that the pull
// request's record has gone, and deletes it.
func (db *DB) deleteUnder(ctx context.Context, part string) error {
	kinds := slices.Concat([]string{waitsPrefix, shownPrefix, prsPrefix, shownPrefix, unmatchedPrefix}, prKinds[1:])
	for _, kind := range kinds {
		if err := db.deleteAll(ctx, kind+part); err != nil {
			return err
		}
	}
	return nil
}

// SentKey names one notification about a pull request. A notification is
// sent at most once per key.
type SentKey struct {
	PR   PRRef
	name string
}

func (k SentKey) key() string { return sentPrefix + prPart(k.PR) + "/" + k.name }

// String gives the key's name below its pull request, for logs.
func (k SentKey) String() string { return k.name }

// ApprovedDM is the key of the reviews complete DM for the seq'th approval.
func ApprovedDM(pr PRRef, seq int) SentKey {
	return SentKey{PR: pr, name: "dm/approved/" + strconv.Itoa(seq)}
}

// ChangesDM is the key of the DM about a review that requests changes. It
// names the review, not the round it belongs to, because a push can move a
// review that has been told but not yet recorded into another round.
func ChangesDM(pr PRRef, review string) SentKey {
	return SentKey{PR: pr, name: "dm/changes/" + segment(review)}
}

// ChecksDM is the key of the checks failed DM for a head commit.
func ChecksDM(pr PRRef, sha string) SentKey {
	return SentKey{PR: pr, name: "dm/checks/" + segment(sha)}
}

// WorkflowDM is the key of the DM about a failed workflow run.
func WorkflowDM(pr PRRef, runID int64) SentKey {
	return SentKey{PR: pr, name: "dm/workflow/" + strconv.FormatInt(runID, 10)}
}

// ChannelApproved is the key of a channel's follow-up to a pull request's
// seq'th approval.
func ChannelApproved(pr PRRef, c chat.Channel, seq int) SentKey {
	return SentKey{PR: pr, name: "ch/" + segment(c.ID) + "/approved/" + strconv.Itoa(seq)}
}

// ChannelTeamApproved is the key of a channel's follow-up to the seq'th
// approval of a team.
func ChannelTeamApproved(pr PRRef, c chat.Channel, team TeamID, seq int) SentKey {
	return SentKey{PR: pr, name: "ch/" + segment(c.ID) + "/approved/" + team.String() + "/" + strconv.Itoa(seq)}
}

// ChannelReReview is the key of a channel's follow-up to a pull request that
// has lost the seq'th approval of a team, or with team zero of the pull
// request as a whole, and needs another.
func ChannelReReview(pr PRRef, c chat.Channel, team TeamID, seq int) SentKey {
	return SentKey{PR: pr, name: "ch/" + segment(c.ID) + "/re_review/" + team.String() + "/" + strconv.Itoa(seq)}
}

// ChannelMerged is the key of a channel's follow-up to a pull request's
// merge.
func ChannelMerged(pr PRRef, c chat.Channel) SentKey {
	return SentKey{PR: pr, name: "ch/" + segment(c.ID) + "/merged"}
}

// ChannelClosed is the key of a channel's follow-up to a pull request closed
// at closedAt, so that closing it again after a reopen is a new follow-up.
func ChannelClosed(pr PRRef, c chat.Channel, closedAt time.Time) SentKey {
	return SentKey{PR: pr, name: "ch/" + segment(c.ID) + "/closed/" + strconv.FormatInt(closedAt.Unix(), 10)}
}

// Sent is the record of a notification that was claimed and perhaps sent.
//
// A record returned by Claim or Sent remembers its version and expiry, so a
// copy that is changed and passed to PutSent is a versioned write.
type Sent struct {
	Key SentKey
	// ClaimedAt is when the notification was claimed. One that is not to be
	// sent has an earlier time, so that nothing waits for its message.
	ClaimedAt time.Time
	// Ref is the message sent. It is empty until the message has gone.
	Ref chat.MessageRef
	// Checks are the checks a checks failed DM lists.
	Checks []string
	// Late is whether the message says that it is late.
	Late bool

	version store.Version
	expires time.Time
}

// sentDoc is a sent notification as stored.
type sentDoc struct {
	ClaimedAt time.Time       `json:"claimed_at"`
	Ref       chat.MessageRef `json:"message_ref,omitempty"`
	Checks    []string        `json:"checks,omitempty"`
	Late      bool            `json:"late,omitempty"`
}

// Claim claims a notification before it is sent. claimed is false if it was
// claimed already, which means it has been sent, is being sent or is not to be.
// The record may be removed after expires; zero means never.
func (db *DB) Claim(ctx context.Context, key SentKey, at, expires time.Time) (s Sent, claimed bool, err error) {
	if key.name == "" {
		return Sent{}, false, errors.New("a sent notification needs a key")
	}
	s = Sent{Key: key, ClaimedAt: at.UTC(), expires: expires}
	rec, err := record(key.key(), sentDoc{ClaimedAt: s.ClaimedAt})
	if err != nil {
		return Sent{}, false, err
	}
	rec.Expires = expires
	v, err := db.s.Create(ctx, rec)
	if errors.Is(err, store.ErrExists) {
		return Sent{}, false, nil
	}
	if err != nil {
		return Sent{}, false, err
	}
	s.version = v
	return s, true, nil
}

// Release gives up a claim, so that the notification can be sent later.
func (db *DB) Release(ctx context.Context, key SentKey) error {
	return db.s.Delete(ctx, key.key())
}

// Sent reads the record of a notification. found is false if it has not been
// claimed.
func (db *DB) Sent(ctx context.Context, key SentKey) (s Sent, found bool, err error) {
	k := key.key()
	r, err := db.s.Get(ctx, k)
	if errors.Is(err, store.ErrNotFound) {
		return Sent{}, false, nil
	}
	if err != nil {
		return Sent{}, false, err
	}
	var d sentDoc
	if err := decode(k, r, &d); err != nil {
		return Sent{}, false, err
	}
	return Sent{Key: key, ClaimedAt: d.ClaimedAt, Ref: d.Ref, Checks: d.Checks, Late: d.Late, version: r.Version, expires: r.Expires}, true, nil
}

// PutSent writes a claimed notification's record back, with the message
// sent. It returns ErrConflict if the record changed or went since it was
// read.
func (db *DB) PutSent(ctx context.Context, s Sent) (Sent, error) {
	if s.version == "" {
		return Sent{}, errors.New("a sent notification must be claimed or read before it is written")
	}
	rec, err := record(s.Key.key(), sentDoc{ClaimedAt: s.ClaimedAt.UTC(), Ref: s.Ref, Checks: s.Checks, Late: s.Late})
	if err != nil {
		return Sent{}, err
	}
	rec.Version, rec.Expires = s.version, s.expires
	v, err := db.s.Put(ctx, rec)
	if err != nil {
		return Sent{}, err
	}
	s.version = v
	return s, nil
}
