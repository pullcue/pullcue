package router

import (
	"slices"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
)

// Happened is when a webhook took place: the time GitHub first attempted it if
// PullCue asked for it again, which first is and otherwise zero, or the time its
// payload gives for its event, or if it gives none the time PullCue received it.
func Happened(first time.Time, e githubapp.Event, received time.Time) time.Time {
	var given time.Time
	switch e := e.(type) {
	case githubapp.PullRequestEvent:
		given = e.UpdatedAt
	case githubapp.PullRequestReviewEvent:
		// The payload says when the review was submitted, which is not when it
		// was dismissed or edited.
		if e.Action == "submitted" {
			given = e.SubmittedAt
		}
	case githubapp.CheckRunEvent:
		given = e.CompletedAt
	case githubapp.StatusEvent:
		given = e.UpdatedAt
	case githubapp.WorkflowRunEvent:
		given = e.UpdatedAt
	}
	switch {
	case !first.IsZero():
		return first
	case !given.IsZero():
		return given
	}
	return received
}

// Fate is what becomes of a webhook about a commit.
type Fate string

// The fates.
const (
	// Ignored is a webhook that nothing follows from.
	Ignored Fate = "ignored"
	// Passed is one that starts a pass for a pull request.
	Passed Fate = "passed"
	// Kept is a failure on a commit that leads to no pull request yet. It is
	// kept until a pass writes a pointer from the commit.
	Kept Fate = "kept"
)

// FinishedCheck is a check run or a commit status, as a webhook reports it.
type FinishedCheck struct {
	Installation records.InstallationID
	Repository   records.RepositoryID
	SHA          string
	// Name is the check run's name or the status's context.
	Name string
	// Finished is whether the webhook says that the check has finished, and
	// Failed whether it says that it failed.
	Finished bool
	Failed   bool
}

// CheckRun is the check of a check_run webhook. Only a completed check run that
// concludes failure, timed_out or startup_failure has failed.
func CheckRun(e githubapp.CheckRunEvent) FinishedCheck {
	done := e.Action == "completed"
	return FinishedCheck{
		Installation: records.InstallationID(e.InstallationID),
		Repository:   records.RepositoryID(e.Repository.ID),
		SHA:          e.HeadSHA,
		Name:         e.Name,
		Finished:     done,
		Failed:       done && failedConclusion(e.Conclusion),
	}
}

// Status is the check of a status webhook. A status of failure or error has
// failed, and one that is pending has not finished.
func Status(e githubapp.StatusEvent) FinishedCheck {
	return FinishedCheck{
		Installation: records.InstallationID(e.InstallationID),
		Repository:   records.RepositoryID(e.Repository.ID),
		SHA:          e.SHA,
		Name:         e.Context,
		Finished:     e.State != "pending",
		Failed:       e.State == "failure" || e.State == "error",
	}
}

func failedConclusion(c string) bool {
	switch c {
	case "failure", "timed_out", "startup_failure":
		return true
	}
	return false
}

// CheckFate says what becomes of a check for one pull request whose head is its
// commit, before anything is read from GitHub. pr is nil if the commit leads to
// no pull request, or to one that has no record yet. a is its author.
//
// A check that failed starts a pass if the author has checks failed ticked on a
// delivery and gets notifications about the repository there. The labels are
// left to the pass, which reads them. One that finished without failing starts a
// pass if the record has it as failed on the commit, so that the record comes to
// say which checks fail now.
func CheckFate(c FinishedCheck, pr *records.PullRequest, a Author) Fate {
	switch {
	case !c.Finished || c.Installation <= 0 || c.Repository <= 0 || c.SHA == "":
		return Ignored
	case pr == nil && c.Failed:
		return Kept
	case pr == nil || pr.State != records.PROpen:
		return Ignored
	case !c.Failed && hasFailed(pr.Checks, c.SHA, c.Name):
		return Passed
	case c.Failed && pr.AuthorID > 0 && len(NoChecks(a, *pr)) < len(a.Destinations):
		return Passed
	}
	return Ignored
}

// NoChecks gives the destinations where an author is not told about failed checks,
// whatever the pull request's labels are, and why.
func NoChecks(a Author, pr records.PullRequest) []Skipped {
	repo := a.Repo
	repo.Filters.RequireLabels, repo.Filters.ExcludeLabels = nil, nil
	var out []Skipped
	for _, d := range a.Destinations {
		if send, why := settings.Decide(a.Person, repo, d.Delivery, settings.ChecksFailed, pr); !send {
			out = append(out, Skipped{Destination: d, Event: records.EventChecksFailed, Why: why})
		}
	}
	return out
}

// PostMergeWindow is how long after a pull request merges a workflow run on
// its merge commit still counts as part of it. A run is judged by its own
// start time, so a redelivered webhook is judged as the original was.
const PostMergeWindow = 24 * time.Hour

// RunFailed reports whether a workflow_run webhook says that the run completed
// and failed. A run that was cancelled or skipped has not failed.
func RunFailed(run githubapp.WorkflowRunEvent) bool {
	return run.Action == "completed" && failedConclusion(run.Conclusion)
}

// RunOf is the run of a workflow_run webhook.
func RunOf(e githubapp.WorkflowRunEvent) records.FailedRun {
	return records.FailedRun{ID: e.RunID, Workflow: e.Name, Branch: e.HeadBranch, Commit: e.HeadSHA, URL: e.URL, StartedAt: e.StartedAt}
}

// NotAfterMerge says why a workflow run does not count as one that a merged pull
// request led to, or gives an empty text if it does: it ran on the merge commit,
// on the base branch, and started within PostMergeWindow of the merge.
func NotAfterMerge(pr records.PullRequest, run records.FailedRun) string {
	switch {
	case pr.MergeSHA != run.Commit:
		return "not the merge commit"
	case run.Branch != pr.BaseBranch:
		return "not the base branch"
	case pr.MergedAt.IsZero() || run.StartedAt.IsZero() || run.StartedAt.Sub(pr.MergedAt) > PostMergeWindow:
		return "outside the window"
	}
	return ""
}

// RunFate says what becomes of a workflow run that failed. pr is the record that
// the merge pointer of its commit leads to, or nil if there is none, and head is
// whether the commit is the head of a pull request. A run on a head commit is
// one of the pull request's own branch, and nobody is told of it here. A pointer
// is written before its record is saved, so a record that does not say merged
// yet soon will.
func RunFate(run records.FailedRun, pr *records.PullRequest, head bool) Fate {
	switch {
	case run.ID <= 0 || run.Commit == "":
		return Ignored
	case pr != nil && pr.State == records.PRMerged:
		return Passed
	case pr == nil && head:
		return Ignored
	}
	return Kept
}

// UnmatchedLife is how long a failure is kept whose commit leads to no pull
// request.
const UnmatchedLife = 24 * time.Hour

// KeepCheck is what is kept of a check that failed. Which check it was is not
// kept: a pass reads the checks from GitHub.
func KeepCheck(c FinishedCheck, happened time.Time) records.Unmatched {
	return records.Unmatched{Installation: c.Installation, Repository: c.Repository, Commit: c.SHA, Happened: happened}
}

// KeepRun is what is kept of a workflow run that failed.
func KeepRun(inst records.InstallationID, repo records.RepositoryID, run records.FailedRun, happened time.Time) records.Unmatched {
	return records.Unmatched{Installation: inst, Repository: repo, Commit: run.Commit, Run: &run, Happened: happened}
}

// KeptFate says what becomes of a failure that was kept for a commit in the Look
// of a pull request's record. It is Passed or Ignored. The pass has Input.Kept,
// the failure's Happened, and its Run or, for a check, the pull request read
// from GitHub with its checks.
func KeptFate(u records.Unmatched, pr records.PullRequest, a Author) Fate {
	if u.Run == nil {
		return CheckFate(FinishedCheck{Installation: u.Installation, Repository: u.Repository, SHA: u.Commit, Finished: true, Failed: true}, &pr, a)
	}
	if pr.MergeSHA != u.Commit {
		// The commit is the pull request's head.
		return RunFate(*u.Run, nil, true)
	}
	return RunFate(*u.Run, &pr, false)
}

// addRun adds the workflow run to the record, if the merge led to it, in the
// place of an earlier attempt.
func (p *pass) addRun() {
	if p.Run == nil || p.next.State != records.PRMerged || NotAfterMerge(p.next, *p.Run) != "" {
		return
	}
	run := *p.Run
	run.StartedAt = time.Time{}
	p.next.Runs = slices.Clone(p.next.Runs)
	i := slices.IndexFunc(p.next.Runs, func(r records.FailedRun) bool { return r.ID == run.ID })
	if i < 0 {
		p.next.Runs = append(p.next.Runs, run)
		return
	}
	p.next.Runs[i] = run
}

// tellRun queues the workflow run for the author, if the merge led to it and
// they do not ignore the workflow. The record's labels are the ones that the
// pull request had when it merged.
func (p *pass) tellRun() {
	why := "the pull request has not merged"
	if p.next.State == records.PRMerged {
		why = NotAfterMerge(p.next, *p.Run)
	}
	if why == "" && settings.IgnoresWorkflow(p.Author.Repo.Filters, p.Run.Workflow) {
		why = "workflow ignored"
	}
	if why != "" {
		for _, d := range p.Author.Destinations {
			p.skip(d, records.EventWorkflowFailed, why)
		}
		return
	}
	p.tell(settings.WorkflowFailed, records.Entry{Event: records.EventWorkflowFailed, Key: records.WorkflowFailedKey(p.Run.ID), Run: p.Run.ID})
}
