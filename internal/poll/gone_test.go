// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package poll

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/githubapp"
	"github.com/pullcue/pullcue/internal/githubapp/githubtest"
	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/store"
)

const (
	leftLine     = `"a repository has left an account's installation, so its pull requests are forgotten" installation=7 account=acme repository=acme/r`
	notCompared  = `"could not compare what is stored about an account's repositories with GitHub's list of them; trying again later" installation=7 account=acme next_in=4h0m0s err=`
	goneLine     = `"the GitHub App is not installed in an account any more, so its pull requests are forgotten" installation=`
	notAsked     = `"could not find out whether an installation of the GitHub App has gone, or could not delete all that is stored about one that has; trying again later" installation=`
	otherAppLine = `"what is stored about an installation is from another GitHub App than the one that PullCue runs as, so it is not compared with GitHub, and nothing of it is deleted" installation=`
)

// storedOf checks which repositories an installation has records of pull requests in.
func (f *fixture) storedOf(when string, inst records.InstallationID, want ...records.RepositoryID) {
	f.Helper()
	if got := f.left(inst); !slices.Equal(got, want) {
		f.Errorf("%s: pull requests of the repositories %v are stored for %d, want %v", when, got, inst, want)
	}
}

// calls gives how often GitHub was asked something since the last time, by the name of the
// operation, but for what every round asks. One on selected repositories also lists them and
// asks which installation covers one.
func (f *fixture) calls() string {
	n := map[string]int{}
	for _, c := range f.gh.Made() {
		if c != "installations" && c != "search" && !strings.HasPrefix(c, "read ") {
			n[c]++
		}
	}
	var out []string
	for _, c := range slices.Sorted(maps.Keys(n)) {
		out = append(out, fmt.Sprintf("%s %d", c, n[c]))
	}
	return strings.Join(out, ", ")
}

// leaves takes a repository out of the installation, for another one or for none. It goes to
// another account, so GitHub's search does not find it any more.
func (f *fixture) leaves(id, to int64) {
	f.gh.Covers[id], f.gh.Repos[id].Name = to, fmt.Sprintf("other/r%d", id)
}

// left gives the repositories that an installation has records of pull requests in, for a
// comparison that stops part way. It gets to them in any order.
func (f *fixture) left(inst records.InstallationID) []records.RepositoryID {
	f.Helper()
	repos, err := f.db.RepositoriesOf(ctx, inst)
	if err != nil {
		f.Fatal(err)
	}
	return slices.Sorted(maps.Keys(repos))
}

// withStored has pull requests of some repositories on record, and lets the time pass until
// the comparison is due.
func (f *fixture) withStored(repos ...int64) *Poller {
	f.Helper()
	for _, id := range repos {
		f.repo(id).Put(at(1), open(1))
	}
	p := f.begin()
	f.run(p)
	f.until(at(day - 5))
	f.run(p)
	f.wantFinished("before a day has passed", at(day-5))
	if got := f.calls(); got != "" && f.gh.Accounts[0].RepositorySelection != selected {
		f.Errorf("%s before a day has passed, want nothing compared", got)
	}
	f.until(at(day))
	f.lines("INFO")
	f.logged.Reset()
	f.made = nil
	return p
}

// A repository that has left the installation, and whose webhook was lost, is forgotten
// within a day. The others are kept, and so is what people and channels have chosen for it.
func TestARepositoryThatHasLeft(t *testing.T) {
	for _, selection := range []string{"all", selected} {
		for _, to := range []int64{0, 8} {
			t.Run(fmt.Sprintf("%s, covered by %d", selection, to), func(t *testing.T) {
				inBubble(t, func(f *fixture) {
					f.gh.Accounts[0].RepositorySelection = selection
					p := f.withStored(100, 200, 300)
					chosen := func() string {
						var got []string
						for _, prefix := range []string{"rules/", "people_repos/", "repo_people/"} {
							recs, err := f.mem.List(ctx, prefix)
							if err != nil {
								t.Fatal(err)
							}
							for _, r := range recs {
								got = append(got, r.Key+string(r.Value))
							}
						}
						return strings.Join(got, "\n")
					}
					before := chosen()
					f.leaves(200, to)
					f.run(p)
					f.storedOf("after a day", 7, 100, 300)
					if got, want := f.calls(), "installation 1, repositories 1"; got != want && selection != selected {
						t.Errorf("asked %q, want %q", got, want)
					}
					f.wantLines("after a day", leftLine+"200 repository_id=200")
					f.wantFinished("after a day", at(day))
					if got := chosen(); got != before || got == "" {
						t.Errorf("what was chosen is\n%s\nwant\n%s", got, before)
					}

					f.until(at(2*day - 5))
					f.run(p)
					if got := f.calls(); got != "" && selection != selected {
						t.Errorf("asked %q before the second day has passed", got)
					}
					f.until(at(2 * day))
					f.run(p)
					if got, want := f.calls(), "repositories 1"; got != want && selection != selected {
						t.Errorf("asked %q with nothing gone, want %q", got, want)
					}
					f.wantLines("with nothing gone")
				})
			})
		}
	}
}

// Whatever makes the list lack a repository that has not left, its pull requests are kept.
// GitHub is asked about each that the list lacks.
func TestAListThatLacksARepository(t *testing.T) {
	// lacks has the list lack some repositories, which GitHub says are covered when it is
	// asked about them.
	lacks := func(repos ...int64) func(*fixture) {
		return func(f *fixture) {
			f.gh.Before = func(op string, _ int64, _ int) error {
				for _, id := range repos {
					switch op {
					case "repositories":
						f.gh.Covers[id] = 0
					case "installation":
						f.gh.Covers[id] = 7
					}
				}
				return nil
			}
		}
	}
	for _, tt := range []struct {
		name  string
		set   func(f *fixture)
		calls string
	}{
		{"the list is behind or skips it", lacks(200), "installation 1, repositories 1"},
		{"the list is empty", lacks(100, 200), "installation 2, repositories 1"},
		{"it had left, and is given back after the list", func(f *fixture) {
			f.gh.Covers[200] = 8
			lacks(200)(f)
		}, "installation 1, repositories 1"},
		{"it has another name", func(f *fixture) { f.gh.Repos[200].Name = "acme/renamed" }, "repositories 1"},
		{"it belongs to another account and is still covered", func(f *fixture) { f.gh.Repos[200].Name = "other/r200" }, "repositories 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				p := f.withStored(100, 200)
				tt.set(f)
				f.run(p)
				f.storedOf("the comparison", 7, 100, 200)
				if got := f.calls(); got != tt.calls {
					t.Errorf("asked %q, want %q", got, tt.calls)
				}
				f.wantLines("the comparison")
				if got := f.entries(); len(got) != 2 {
					t.Errorf("queued %q, want what the first round found and no more", got)
				}
			})
		})
	}
}

// The list is asked for as the installation, and its answer can say that so few calls are
// left that they are kept for webhooks. Nothing is then asked about what the list lacks. The
// questions are asked as the GitHub App and say nothing of that, but once GitHub refuses the
// list or a question for a rate limit, nothing more is asked and the rounds wait.
func TestAComparisonUsesTheAllowance(t *testing.T) {
	low := githubapp.Limit{Installation: 7, Resource: "core", Remaining: 10, Total: 5000, Reset: at(day + 12)}
	refused := githubtest.RefusedLimit(at(day + 60))
	for _, tt := range []struct {
		name, op string
		err      error
		calls    string
		why      Reason
	}{
		{"few calls are left after the list", "repositories", nil, "repositories 1", Reserved},
		{"the list is refused", "repositories", refused, "repositories 1", Refused},
		{"a question is refused", "installation", refused, "installation 1, repositories 1", Refused},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				p := f.withStored(100, 200, 300)
				for _, id := range []int64{100, 200, 300} {
					f.leaves(id, 0)
				}
				f.gh.Before = func(op string, _ int64, _ int) error {
					if op != tt.op {
						return nil
					}
					if tt.err == nil {
						p.allowances.Observe(low)
					}
					return tt.err
				}
				f.run(p)
				f.storedOf("the comparison", 7, 100, 200, 300)
				if got := f.calls(); got != tt.calls {
					t.Errorf("asked %q, want %q", got, tt.calls)
				}
				f.wantLines("the comparison", notCompared)
				if w := p.allowances.Held(7, f.now()); w == nil || w.Why != tt.why {
					t.Errorf("the rounds wait for %+v, want the reason %v", w, tt.why)
				}
			})
		})
	}
}

// Rounds that fail do not keep the comparison away.
func TestARoundThatFailsStillCompares(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.withStored(100, 200)
		f.leaves(200, 0)
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "search" {
				return githubtest.ErrBad
			}
			return nil
		}
		f.run(p)
		f.storedOf("the round", 7, 100)
		f.wantFinished("the round", at(day-5))
	})
}

// An error of any kind deletes nothing. The round finishes all the same, and the comparison
// is made again 4 hours later and not at each round.
func TestAComparisonThatFails(t *testing.T) {
	suspended := &githubapp.Error{Method: "GET", Path: "/x", Status: 403, Message: "This installation has been suspended"}
	for _, tt := range []struct {
		op  string
		err error
	}{
		{"repositories", githubtest.ErrBad},
		{"installation", githubtest.ErrBad},
		{"repositories", suspended},
		{"repositories", githubtest.RefusedLimit(at(day + 2))},
		{"installation", githubtest.RefusedLimit(at(day + 2))},
		{"repositories", fmt.Errorf("GitHub gives no token: %w", githubapp.ErrInstallationGone)},
	} {
		t.Run(fmt.Sprintf("%s, %v", tt.op, tt.err), func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				p := f.withStored(100, 200)
				f.leaves(200, 0)
				f.gh.Repos[100].Put(at(day-1), open(2))
				f.gh.Before = func(op string, _ int64, _ int) error {
					if op == tt.op {
						return tt.err
					}
					return nil
				}
				f.run(p)
				f.gh.Before = nil
				f.storedOf("when it fails", 7, 100, 200)
				f.wantPasses("when it fails", "r100#2 18 09:55")
				f.wantFinished("when it fails", at(day))
				f.wantLines("when it fails", doneLine, notCompared)
				f.calls()

				f.until(at(day + 4*60 - 5))
				f.run(p)
				if got := f.calls(); got != "" {
					t.Errorf("asked %q before 4 hours have passed", got)
				}
				f.until(at(day + 4*60))
				f.run(p)
				f.storedOf("4 hours later", 7, 100)
				f.wantLines("4 hours later", leftLine+"200")
			})
		})
	}
}

// The GitHub App is uninstalled while a round is made. The round ends with that, and no
// comparison is tried.
func TestAnInstallationThatGoesDuringARound(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.withStored(100, 200)
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "installations" {
				return nil
			}
			return fmt.Errorf("GitHub gives no token: %w", githubapp.ErrInstallationGone)
		}
		f.run(p)
		f.storedOf("the round", 7, 100, 200)
		if got := f.calls(); got != "" {
			t.Errorf("asked %q", got)
		}
		if got := f.lines("WARN"); len(got) != 0 {
			t.Errorf("logged %q", got)
		}
	})
}

// unlisted is a store that cannot list the pull requests.
type unlisted struct{ *store.Memory }

func (s unlisted) List(ctx context.Context, prefix string) ([]store.Record, error) {
	if strings.HasPrefix(prefix, "prs/") {
		return nil, errors.New("the store is down")
	}
	return s.Memory.List(ctx, prefix)
}

func TestTheStoredRepositoriesCannotBeRead(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.withStored(100)
		works := f.db
		f.db = records.New(unlisted{f.mem})
		p := f.copyOf()
		f.db = works
		f.run(p)
		f.wantLines("the round", notCompared+`"reading which repositories something is stored about: the store is down"`)
		f.wantFinished("the round", at(day))
	})
}

// A repository joins after the store was read, and its first pull request is recorded. The
// list lacks it still, but it is not among those compared.
func TestARepositoryThatJoinsDuringAComparison(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.withStored(100, 200)
		f.leaves(200, 0)
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "repositories" {
				if _, err := f.db.SavePR(ctx, records.PullRequest{Ref: records.PRRef{Installation: 7, Repository: 300, Number: 1}}); err != nil {
					t.Error(err)
				}
			}
			return nil
		}
		f.run(p)
		f.storedOf("the comparison", 7, 100, 300)
	})
}

// GitHub's list does not have a suspended installation's repositories to compare with, and
// nothing is asked.
func TestASuspendedInstallationIsNotCompared(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.withStored(100, 200)
		f.leaves(200, 0)
		f.gh.Accounts[0].SuspendedAt = at(day - 1)
		for n := range 3 {
			f.until(at((n + 1) * day))
			f.run(p)
		}
		f.storedOf("while suspended", 7, 100, 200)
		// GitHub's list of installations can leave it out too.
		f.gh.Lacks, f.gh.Accounts = map[int64]bool{7: true}, nil
		f.until(at(4 * day))
		f.run(p)
		f.storedOf("while suspended and not listed", 7, 100, 200)
		if got, want := f.calls(), "installation exists 1"; got != want {
			t.Errorf("asked %q, want %q", got, want)
		}
	})
}

// PullCue runs as another GitHub App than the one that the records are from. To that one
// nothing of what is stored exists.
func TestTheRecordsOfAnotherGitHubApp(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.withStored(100, 200)
		f.leaves(200, 0)
		for _, inst := range []records.InstallationID{8, 9} {
			if _, err := f.db.AddRounds(ctx, inst, 2, at(0), at(0)); err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.SavePR(ctx, records.PullRequest{Ref: records.PRRef{Installation: inst, Repository: 400, Number: 1}}); err != nil {
				t.Fatal(err)
			}
		}
		// GitHub has 8, and does not have 9.
		f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"))
		f.run(p)
		f.wantLines("the first run", leftLine+"200", otherAppLine+"8 app_id=2", otherAppLine+"9 app_id=2")
		for n := 2; n <= 3; n++ {
			f.until(at(n * day))
			f.run(p)
		}
		f.storedOf("in the end", 8, 400)
		f.storedOf("in the end", 9, 400)
		f.wantLines("the later runs")
		if got := f.calls(); strings.Contains(got, "exists") {
			t.Errorf("asked %q, want nothing about an installation of another app", got)
		}
	})
}

// other is a second installation, 8, with a pull request on record. It makes its record of
// rounds, and gives the poller once a comparison is due.
func (f *fixture) other() *Poller {
	f.Helper()
	f.gh.Accounts = append(f.gh.Accounts, account(8, "beta"))
	r := f.gh.Repo(500)
	r.Name = "beta/r500"
	r.Put(at(1), open(1))
	f.gh.Covers[500] = 8
	p := f.withStored(100)
	f.storedOf("before", 8, 500)
	return p
}

// hasRounds checks which installations have a record of rounds.
func (f *fixture) hasRounds(when string, want ...string) {
	f.Helper()
	recs, err := f.mem.List(ctx, "polls/")
	if err != nil {
		f.Fatal(err)
	}
	var got []string
	for _, r := range recs {
		got = append(got, strings.TrimPrefix(r.Key, "polls/"))
	}
	if !slices.Equal(got, want) {
		f.Errorf("%s: the installations %v have a record of rounds, want %v", when, got, want)
	}
}

// What is stored about an installation that has gone is deleted within a day, once GitHub
// says that there is none. One that the list lacks, or that PullCue does not serve, is kept
// for as long as it exists.
func TestAnInstallationThatHasGone(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.other()
		f.gh.Accounts, f.gh.Lacks = f.gh.Accounts[:1], map[int64]bool{8: true}
		before := f.record(8)
		for range 2 {
			f.run(p)
			f.until(f.now().Add(Interval))
		}
		f.storedOf("while it exists", 8, 500)
		if got, want := f.calls(), "installation exists 1, repositories 1"; got != want {
			t.Errorf("asked %q in two rounds, want %q", got, want)
		}
		if r := f.record(8); !r.FinishedStart.Equal(before.FinishedStart) || !r.FinishedAt.Equal(before.FinishedAt) {
			t.Errorf("the last finished round was from %v to %v, want it left at %v to %v", r.FinishedStart, r.FinishedAt, before.FinishedStart, before.FinishedAt)
		}

		f.gh.Lacks = nil
		f.until(at(2*day - 5))
		f.run(p)
		f.storedOf("within a day", 8, 500)
		f.wantLines("within a day")
		f.until(at(2 * day))
		f.run(p)
		f.storedOf("after a day", 8)
		f.storedOf("after a day", 7, 100)
		f.hasRounds("after a day", "7")
		f.wantLines("after a day", goneLine+"8 account=beta repositories=1")
	})
}

func TestAnInstallationThatCannotBeAskedFor(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.other()
		f.gh.Accounts = f.gh.Accounts[:1]
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "installation exists" {
				return githubtest.ErrBad
			}
			return nil
		}
		f.run(p)
		f.storedOf("when GitHub does not say", 8, 500)
		f.wantLines("when GitHub does not say", notAsked+"8 next_in=4h0m0s err=")
		f.gh.Before = nil
		f.until(at(day + 4*60 - 5))
		f.run(p)
		f.storedOf("before 4 hours have passed", 8, 500)
		f.until(at(day + 4*60))
		f.run(p)
		f.storedOf("4 hours later", 8)
		f.hasRounds("4 hours later", "7")
	})
}

// The webhook of a removal comes while a pass is in hand, whose record is written after the
// deletion. An installation's is found by the next rounds, and a repository's within a day.
func TestARecordWrittenAfterARemoval(t *testing.T) {
	for _, tt := range []struct {
		name  string
		event githubapp.Event
		// left is what is still stored of 200 about 5 minutes later, and calls what GitHub is
		// asked then.
		left  []records.RepositoryID
		calls string
	}{
		{"a repository", githubapp.InstallationRepositoriesEvent{Action: "removed", InstallationID: 7, RemovedRepositoryIDs: []int64{200}}, []records.RepositoryID{200}, ""},
		{"an installation", githubapp.InstallationEvent{Action: "deleted", InstallationID: 7}, nil, "installation exists 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				p := f.begin()
				f.repo(200).Put(at(1), open(1))
				passes := p.passes.(noted).Runner
				f.gh.Takes = time.Second
				f.gh.Before = func(op string, _ int64, _ int) error {
					if op != "read" {
						return nil
					}
					f.gh.Mu.Lock()
					f.gh.Covers[200] = 0
					if tt.left == nil {
						f.gh.Accounts = nil
					}
					f.gh.Mu.Unlock()
					return passes.Handle(ctx, githubapp.Delivery{GUID: "g", Event: tt.event}, f.now())
				}
				f.run(p)
				f.gh.Before = nil
				f.storedOf("after the pass", 7, 200)
				f.calls()

				f.until(at(10))
				f.run(p)
				f.storedOf("in the next run", 7, tt.left...)
				if got := f.calls(); got != tt.calls {
					t.Errorf("asked %q in the next run, want %q", got, tt.calls)
				}
				f.until(at(day))
				f.run(p)
				f.storedOf("a day later", 7)
			})
		})
	}
}

// The webhook of an uninstallation has led to the deletion of everything. Nothing is left
// but the record of rounds, and that goes with no line above DEBUG.
func TestAnInstallationWhoseWebhookCame(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.other()
		f.gh.Accounts = f.gh.Accounts[:1]
		if err := f.db.InstallationRemoved(ctx, 8, f.now()); err != nil {
			t.Fatal(err)
		}
		f.until(at(day + 5))
		f.run(p)
		f.hasRounds("the next run", "7")
		f.wantLines("the next run")
	})
}

// Two copies make one comparison between them.
func TestTwoCopiesCompareOnce(t *testing.T) {
	inBubble(t, func(f *fixture) {
		a := f.other()
		b := f.copyOf()
		f.gh.Accounts = f.gh.Accounts[:1]
		f.gh.Lacks = map[int64]bool{8: true}
		f.leaves(100, 0)
		f.gh.Before = func(string, int64, int) error { time.Sleep(time.Second); return nil }
		for range 3 {
			done := make(chan struct{})
			go func() { defer close(done); f.run(a) }()
			f.run(b)
			<-done
			f.until(f.now().Truncate(Interval).Add(Interval))
		}
		if got, want := f.calls(), "installation 1, installation exists 1, repositories 1"; got != want {
			t.Errorf("asked %q, want %q", got, want)
		}
		f.storedOf("in the end", 7)
		f.storedOf("in the end", 8, 500)
	})
}

// Another copy takes the claim over while a comparison goes on, which then deletes no more.
func TestAClaimThatIsLostDuringAComparison(t *testing.T) {
	takeOver := func(f *fixture, inst records.InstallationID) {
		if _, claimed, err := f.db.ClaimRound(ctx, f.record(inst), "other", at(2*day)); err != nil || !claimed {
			f.Errorf("not taken over: %v", err)
		}
	}
	t.Run("a repository", func(t *testing.T) {
		inBubble(t, func(f *fixture) {
			p := f.withStored(100, 200, 300)
			clear(f.gh.Covers)
			n := 0
			f.gh.Before = func(op string, _ int64, _ int) error {
				if op == "installation" {
					if n++; n == 2 {
						takeOver(f, 7)
					}
				}
				return nil
			}
			f.run(p)
			if got := f.left(7); len(got) != 2 {
				t.Errorf("pull requests of the repositories %v are stored, want those of two", got)
			}
			f.wantLines("the comparison", leftLine, endedLine)
			if r := f.record(7); r.Holder != "other" || !r.CompareAt.Equal(at(day)) {
				t.Errorf("the record is %+v, want the other copy's, with the comparison due", r)
			}
		})
	})
	t.Run("an installation", func(t *testing.T) {
		inBubble(t, func(f *fixture) {
			p := f.other()
			f.gh.Accounts = f.gh.Accounts[:1]
			f.gh.Before = func(op string, _ int64, _ int) error {
				if op == "installation exists" {
					takeOver(f, 8)
				}
				return nil
			}
			f.run(p)
			f.storedOf("the comparison", 8, 500)
			f.wantLines("the comparison")
			if r := f.record(8); r.Holder != "other" {
				t.Errorf("the record is %+v, want the other copy's", r)
			}
		})
	})
}

// The webhook of a removal comes while GitHub is asked for the installation, and a renewal of
// the claim finds that. It is no failure, and the next run deletes the record.
func TestAWebhookDuringAComparison(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.other()
		f.gh.Accounts = f.gh.Accounts[:1]
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "installation exists" {
				if err := f.db.InstallationRemoved(ctx, 8, f.now()); err != nil {
					t.Error(err)
				}
				time.Sleep(2 * time.Minute)
			}
			return nil
		}
		f.run(p)
		f.gh.Before = nil
		f.wantLines("the comparison")
		if r := f.record(8); !r.CompareAt.IsZero() {
			t.Errorf("the next comparison is due at %v, want it due at once", r.CompareAt)
		}
		f.until(at(day + 10))
		f.run(p)
		f.hasRounds("the next run", "7")
		f.wantLines("the next run")
	})
}

// GitHub says that the installation has gone, and what is stored about it cannot be
// deleted. The line is true of that too, and it is tried again.
func TestAnInstallationThatCannotBeDeleted(t *testing.T) {
	inBubble(t, func(f *fixture) {
		f.other()
		f.gh.Accounts = f.gh.Accounts[:1]
		works := f.db
		f.db = records.New(undeletable{f.mem})
		p := f.copyOf()
		f.db = works
		f.run(p)
		f.storedOf("the comparison", 8, 500)
		f.wantLines("the comparison", notAsked+`8 next_in=4h0m0s err="deleting what is stored about the installation: the store is down"`)
		p = f.copyOf()
		f.until(at(day + 4*60))
		f.run(p)
		f.hasRounds("4 hours later", "7")
	})
}

// undeletable is a store that cannot delete pull requests.
type undeletable struct{ *store.Memory }

func (s undeletable) Delete(ctx context.Context, key string) error {
	if strings.HasPrefix(key, "prs/") {
		return errors.New("the store is down")
	}
	return s.Memory.Delete(ctx, key)
}

// A stop during a comparison leaves it due, and gives the claim up.
func TestAStopDuringAComparison(t *testing.T) {
	for op, inst := range map[string]records.InstallationID{"repositories": 7, "installation exists": 8} {
		t.Run(op, func(t *testing.T) {
			inBubble(t, func(f *fixture) {
				p := f.other()
				f.gh.Accounts = f.gh.Accounts[:1]
				if inst == 7 {
					f.gh.Covers[100] = 0
				}
				stopped, stop := context.WithCancel(ctx)
				f.gh.Before = func(got string, _ int64, _ int) error {
					if got == op {
						stop()
					}
					return nil
				}
				if err := p.Run(stopped); err != nil {
					t.Errorf("Run = %v", err)
				}
				f.storedOf("the stop", 7, 100)
				f.storedOf("the stop", 8, 500)
				if r := f.record(inst); r.Holder != "" || !r.CompareAt.Equal(at(day)) {
					t.Errorf("the record is %+v; want no claim, and the comparison due", r)
				}
				for _, line := range f.lines("WARN") {
					t.Errorf("logged %s", line)
				}
			})
		})
	}
}

// A comparison that takes too long is cut short, and goes on 4 hours later. The claim is
// kept meanwhile.
func TestALongComparison(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.withStored(100, 200)
		f.leaves(100, 0)
		f.leaves(200, 0)
		n := 0
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "installation" {
				if n++; n == 2 {
					time.Sleep(compareLimit + time.Second)
				}
			}
			return nil
		}
		f.run(p)
		if got := f.left(7); len(got) != 1 {
			t.Errorf("pull requests of the repositories %v are stored, want those of one", got)
		}
		f.wantLines("the first comparison", leftLine, notCompared)
		f.wantFinished("the first comparison", at(day))
		f.until(at(day + 4*60 + 10))
		f.run(p)
		f.storedOf("the next comparison", 7)
	})
}

func TestAnInstallationThatTakesTooLongToAskFor(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.other()
		f.gh.Accounts = f.gh.Accounts[:1]
		f.gh.Before = func(op string, _ int64, _ int) error {
			if op == "installation exists" {
				time.Sleep(compareLimit + time.Second)
			}
			return nil
		}
		f.run(p)
		f.storedOf("the comparison", 8, 500)
		f.wantLines("the comparison", notAsked+"8")
	})
}

// While GitHub's allowance is kept for webhooks nothing is compared, or read from the
// store for it. The comparison stays due.
func TestAComparisonWaitsForTheAllowance(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.withStored(100, 200)
		f.leaves(200, 0)
		f.gh.Before = func(op string, inst int64, _ int) error {
			if op == "search" {
				p.allowances.Observe(githubapp.Limit{Installation: inst, Resource: "core", Remaining: 10, Total: 5000, Reset: at(day + 12)})
			}
			return nil
		}
		f.run(p)
		f.storedOf("while it waits", 7, 100, 200)
		if got := f.calls(); got != "" {
			t.Errorf("asked %q while it waits", got)
		}
		f.gh.Before = nil
		f.until(at(day + 15))
		f.run(p)
		f.storedOf("afterwards", 7, 100)
	})
}

// A damaged record of an installation that PullCue does not serve does not say which
// GitHub App it is from. It is left alone, and the log says so once.
func TestADamagedRecordThatIsNotServed(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.other()
		f.gh.Accounts = f.gh.Accounts[:1]
		if _, err := f.mem.Put(ctx, store.Record{Key: "polls/8", Value: []byte(`"damaged"`)}); err != nil {
			t.Fatal(err)
		}
		for n := range 3 {
			f.until(at((n + 1) * day))
			f.run(p)
		}
		f.storedOf("in the end", 8, 500)
		f.hasRounds("in the end", "7", "8")
		f.wantLines("in the end", `"the record of the rounds of an installation that PullCue does not serve is damaged, and does not say which GitHub App it is from, so nothing that is stored about the installation is deleted" err="reading the record \"polls/8\"`)
	})
}

func TestDue(t *testing.T) {
	inBubble(t, func(f *fixture) {
		p := f.copyOf()
		for _, tt := range []struct {
			app  int64
			at   time.Time
			want bool
		}{
			{1, time.Time{}, true}, {1, at(0), true}, {1, at(-5), true}, {1, at(1), false}, {1, at(day), false},
			{1, at(day + 4*60), false}, {1, at(400 * day), true}, {2, at(0), false}, {0, at(0), false},
		} {
			if got := p.due(records.Rounds{App: tt.app, CompareAt: tt.at}); got != tt.want {
				t.Errorf("due as app %d at %v = %v, want %v", tt.app, tt.at, got, tt.want)
			}
		}
	})
}
