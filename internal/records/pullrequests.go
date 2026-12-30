// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package records

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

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
	// Reviewers are the accounts that have reviewed for the team, sorted.
	Reviewers []GitHubUserID `json:"reviewer_ids,omitempty"`
	// Approvers are the accounts to name for a team's approval that stands, in
	// GitHub's order. It is empty for one that does not stand, for one that
	// nobody is known to have given for the team, and for the pull request as a
	// whole, whose approvers PullRequest.Approvers holds.
	Approvers []Approver `json:"approved_by,omitempty"`
}

// Approver is an account that gives a team's approval.
type Approver struct {
	// ID is what identifies the account. It is zero for an account of a kind
	// that GitHub gives no ID for.
	ID GitHubUserID `json:"id,omitempty"`
	// Login is the account's name, for showing.
	Login string `json:"login"`
}

// ApproverLogins gives the logins of Approvers.
func (a Approval) ApproverLogins() []string {
	var out []string
	for _, by := range a.Approvers {
		out = append(out, by.Login)
	}
	return out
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
	// ReadyAt is when the pull request was opened, or when it was last marked
	// ready for review if it was a draft. It is zero in a record saved before
	// PullCue kept it.
	ReadyAt time.Time
	// UpdatedAt is GitHub's update time of the pull request when last read. It is zero
	// in a record saved before PullCue kept it.
	UpdatedAt time.Time
	HeadSHA   string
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
	// Round counts the rounds of requested changes.
	Round int
	// Requests holds, for each reviewer whose latest review requests changes,
	// that review, in the order of ChangeRequest.Reviewer.
	Requests []ChangeRequest
	// Channels holds each channel that a rule has matched the pull request
	// for, in the order they were first matched.
	Channels []PRChannel
	// Checks are the checks that had failed when the pull request was last read while
	// it was open. A record that 0.1.0 saved may have none although some had failed.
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
	// Saved is when a pass last saved the record, to the millisecond. It only goes
	// forward, whatever the clock says, so no two saves are alike.
	Saved time.Time
	// Owed are the entries that the pass decided, until they are in the queue.
	Owed []Entry

	version store.Version
	expires time.Time
}

// ChangeRequest is a review that requests changes, and that is its reviewer's
// latest.
type ChangeRequest struct {
	// ReviewerID is the reviewer's account. It is zero if the account has been
	// deleted, or is of a kind that GitHub gives no ID for.
	ReviewerID GitHubUserID `json:"reviewer_id,omitempty"`
	// Login is the reviewer's name, for showing. It is empty if the account has
	// been deleted.
	Login string `json:"login,omitempty"`
	// Review is GitHub's ID for the review, and URL its page.
	Review string `json:"review"`
	URL    string `json:"url,omitempty"`
	// Text is the start of what the reviewer wrote in the review, as plain
	// text, and TextCut whether there is more of it.
	Text    string `json:"text,omitempty"`
	TextCut bool   `json:"text_cut,omitempty"`
}

// Reviewer identifies the reviewer for an entry and its event key: by their
// account's ID or, since reviewers without one cannot be told apart, by their
// review.
func (c ChangeRequest) Reviewer() string {
	if c.ReviewerID == 0 {
		return c.Review
	}
	return c.ReviewerID.String()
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
	// Queued is when an entry about them was last queued for the author. It is
	// about every check that had failed by then.
	Queued time.Time `json:"queued,omitzero"`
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
	Installation   InstallationID  `json:"installation_id"`
	RepositoryID   RepositoryID    `json:"repository_id"`
	Number         int             `json:"number"`
	Repository     string          `json:"repository"`
	Title          string          `json:"title"`
	URL            string          `json:"url"`
	BaseBranch     string          `json:"base_branch"`
	AuthorID       GitHubUserID    `json:"author_id"`
	AuthorLogin    string          `json:"author_login"`
	State          PRState         `json:"state"`
	Draft          bool            `json:"draft"`
	ReadyAt        *time.Time      `json:"ready_at,omitempty"`
	UpdatedAt      *time.Time      `json:"updated_at,omitempty"`
	HeadSHA        string          `json:"head_sha"`
	MergeSHA       string          `json:"merge_sha,omitempty"`
	MergedAt       *time.Time      `json:"merged_at,omitempty"`
	ClosedAt       *time.Time      `json:"closed_at,omitempty"`
	Labels         []string        `json:"labels"`
	ReviewRequests int             `json:"review_requests"`
	Teams          []TeamID        `json:"teams"`
	Approved       bool            `json:"approved"`
	ApprovalSeq    int             `json:"approval_seq"`
	Approvers      []string        `json:"approvers"`
	Approving      []string        `json:"approving_reviews,omitempty"`
	Approvals      []Approval      `json:"approvals,omitempty"`
	ChangeRequests []string        `json:"change_requests"`
	ChangesHead    string          `json:"changes_head,omitempty"`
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
		ReadyAt:        timePtr(p.ReadyAt),
		UpdatedAt:      timePtr(p.UpdatedAt),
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
	}
	if p.Checks.Head != "" {
		d.Checks = &HeadChecks{Head: p.Checks.Head, Failed: nonNil(p.Checks.Failed), Queued: p.Checks.Queued}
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
		ReadyAt:        timeVal(d.ReadyAt),
		UpdatedAt:      timeVal(d.UpdatedAt),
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
)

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
// request, unless it is already there. It has no expiry: it is deleted with the
// pull request's record, whatever the head commit is by then.
func (db *DB) PutHead(ctx context.Context, ref PRRef, sha string) error {
	if sha == "" {
		return errors.New("a head pointer needs a commit")
	}
	return db.createIfAbsent(ctx, headKey(ref, sha), emptyValue, time.Time{})
}

// PRsWithHead returns the pull requests in a repository that have a head pointer
// from the commit, in key order. It is the head commit of each, or was.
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

// DeleteRepository deletes everything stored about the pull requests of a
// repository, and what PullCue 0.1.0 noted of the webhooks that it missed.
func (db *DB) DeleteRepository(ctx context.Context, inst InstallationID, repo RepositoryID) error {
	if err := db.s.Delete(ctx, looksPrefix+installationPart(inst)+repo.String()); err != nil {
		return err
	}
	return db.deleteUnder(ctx, repoPart(inst, repo))
}

// RepositoriesOf gives the repositories that an installation has records of pull requests
// in, each with its name as owner/name as one of those records has it. The name is empty
// if that record is damaged. It reads every record of a pull request of the installation.
func (db *DB) RepositoriesOf(ctx context.Context, inst InstallationID) (map[RepositoryID]string, error) {
	prefix := prsPrefix + installationPart(inst)
	recs, err := db.s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	repos := map[RepositoryID]string{}
	for _, r := range recs {
		part, _, _ := strings.Cut(strings.TrimPrefix(r.Key, prefix), "/")
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the record %q names no repository", r.Key)
		}
		if _, found := repos[RepositoryID(n)]; found {
			continue
		}
		var d struct {
			Repository string `json:"repository"`
		}
		_ = decode(r.Key, r, &d)
		repos[RepositoryID(n)] = d.Repository
	}
	return repos, nil
}

// InstallationRemoved deletes everything stored about the pull requests of an installation
// that a webhook says was removed, and ends the round of it that a copy may be making. A
// pass in hand can still write a pull request's record afterwards. So the record of rounds
// stays, and leads to what is left: it is to be compared with GitHub's list from now on,
// and DeleteInstallation then deletes both. If the deletion fails part way, that is made
// good in the same way. A damaged record of rounds leads to nothing, and is deleted too.
func (db *DB) InstallationRemoved(ctx context.Context, inst InstallationID, now time.Time) error {
	err := db.dropRound(ctx, inst, now)
	if _, damaged := errors.AsType[*DamagedError](err); damaged {
		return db.DeleteInstallation(ctx, inst)
	}
	if err != nil {
		return err
	}
	return db.deletePRsOf(ctx, inst)
}

// DeleteInstallation deletes everything stored about the pull requests of an
// installation, what PullCue 0.1.0 noted of the webhooks that its repositories missed, and
// the record of its rounds. That record goes last, so that after a failure part way it
// still shows that something of the installation is stored.
func (db *DB) DeleteInstallation(ctx context.Context, inst InstallationID) error {
	if err := db.deletePRsOf(ctx, inst); err != nil {
		return err
	}
	return db.s.Delete(ctx, RoundsKey(inst))
}

func (db *DB) deletePRsOf(ctx context.Context, inst InstallationID) error {
	if err := db.deleteAll(ctx, looksPrefix+installationPart(inst)); err != nil {
		return err
	}
	return db.deleteUnder(ctx, installationPart(inst))
}

// deleteUnder deletes every record about pull requests whose key goes on with part, each
// kind in turn. The pull requests' records come after all that belongs to them. The daily
// comparison with GitHub's lists goes by those records, so after a failure part way it
// finds that there is something left. What destinations have been shown goes just before
// them, because a pass that finds a pull request's record without it takes it that nobody
// has been told anything. It is deleted once more after them, for one written in between.
// From then on a worker that writes one finds that the pull request's record has gone, and
// deletes it.
//
// If the deletion stops after the pointers, and the repository has been given back since, a
// pull request's record is left without them. An open one gets a head pointer at the next
// push, and until then only the rounds find a check that fails. One that has merged gets no
// merge pointer again. Nobody is then told of a workflow that fails after the merge,
// because a run that a round finds is looked up by that pointer too.
func (db *DB) deleteUnder(ctx context.Context, part string) error {
	for _, kind := range []string{waitsPrefix, unmatchedPrefix, headsPrefix, mergePrefix, shownPrefix, prsPrefix, shownPrefix} {
		if err := db.deleteAll(ctx, kind+part); err != nil {
			return err
		}
	}
	return nil
}

// sweepPR deletes the record of a pull request whose expiry has passed, by its
// key, and everything else stored about the pull request. The record goes last, so
// that a failure part way leaves the rest to the next sweep. What its destinations
// have been shown is deleted once more after it, as deleteUnder does.
//
// A pull request has a head pointer from each commit that a pass has found at its
// head, and nothing names them all. So the pointers of its whole repository are
// listed, once in a sweep, and heads keeps the listings between calls.
func (db *DB) sweepPR(ctx context.Context, key string, now time.Time, heads map[string][]store.Record) error {
	r, expired, err := db.stillExpired(ctx, key, now)
	if err != nil || !expired {
		// One that has not expired any more has been opened again.
		return err
	}
	part := strings.TrimPrefix(key, prsPrefix)
	if err := db.deleteAll(ctx, shownPrefix+part+"/"); err != nil {
		return err
	}
	repo, number := path.Split(part)
	if _, listed := heads[repo]; !listed {
		if heads[repo], err = db.s.List(ctx, headsPrefix+repo); err != nil {
			return err
		}
	}
	for _, h := range heads[repo] {
		if strings.HasSuffix(h.Key, "/"+number) {
			if err := db.s.Delete(ctx, h.Key); err != nil {
				return err
			}
		}
	}
	var d prDoc
	if err := decode(key, r, &d); err == nil && d.MergeSHA != "" {
		if err := db.s.Delete(ctx, mergeKey(d.Installation, d.RepositoryID, d.MergeSHA)); err != nil {
			return err
		}
	}
	if err := db.s.Delete(ctx, key); err != nil {
		return err
	}
	return db.deleteAll(ctx, shownPrefix+part+"/")
}
