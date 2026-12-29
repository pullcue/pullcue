// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package githubapp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// peopleGitHub stands in for GitHub's answers about people. alice is account 1
// throughout, and account 2 is somebody else.
type peopleGitHub struct {
	mu sync.Mutex
	// accounts are the accounts by login, as GitHub has them now.
	accounts map[string]int64
	// hidden are accounts that are not given for their ID.
	hidden map[int64]bool
	// may are the accounts for which the answer to a question is yes.
	may map[int64]bool
	// answers, if set, are the accounts that successive answers name instead.
	answers []int64
	// readErr fails the reads by ID, and readTakes delays them.
	readErr   error
	readTakes time.Duration
	// calls are the calls made, in order.
	calls []string
}

func (g *peopleGitHub) called(call string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, call)
}

func (g *peopleGitHub) reads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if strings.HasPrefix(c, "user") {
			n++
		}
	}
	return n
}

// account finds the account that an answer about login names.
func (g *peopleGitHub) account(login string) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.answers) > 0 {
		id := g.answers[0]
		g.answers = g.answers[1:]
		return id, nil
	}
	id, ok := g.accounts[strings.ToLower(login)]
	if !ok {
		return 0, &Error{Status: http.StatusNotFound}
	}
	return id, nil
}

func (g *peopleGitHub) UserByID(ctx context.Context, _, id int64) (Account, bool, error) {
	g.called("user")
	select {
	case <-time.After(g.readTakes):
	case <-ctx.Done():
		return Account{}, false, ctx.Err()
	}
	if g.readErr != nil {
		return Account{}, false, g.readErr
	}
	for login, a := range g.accounts {
		if a == id && !g.hidden[id] {
			return Account{ID: id, Login: login}, true, nil
		}
	}
	return Account{}, false, nil
}

func (g *peopleGitHub) Permission(_ context.Context, _ int64, _, _, login string) (string, int64, error) {
	g.called("permission " + login)
	id, err := g.account(login)
	if err != nil {
		return "", 0, err
	}
	if g.may[id] {
		return PermissionRead, id, nil
	}
	return PermissionNone, id, nil
}

// Membership answers not found for anyone who is no member, as GitHub does.
func (g *peopleGitHub) Membership(_ context.Context, _ int64, _, login string) (bool, int64, error) {
	g.called("membership " + login)
	id, err := g.account(login)
	if err != nil {
		return false, 0, err
	}
	if !g.may[id] {
		return false, 0, &Error{Status: http.StatusNotFound}
	}
	return true, id, nil
}

func (g *peopleGitHub) TeamMember(_ context.Context, _ int64, _, _, login string) (bool, error) {
	g.called("team " + login)
	return g.may[g.accounts[strings.ToLower(login)]], nil
}

// The three questions.
var questions = map[string]func(p *People, ctx context.Context, who Account) (bool, error){
	"permission": func(p *People, ctx context.Context, who Account) (bool, error) {
		return p.CanRead(ctx, 7, "acme", "api", who)
	},
	"membership": func(p *People, ctx context.Context, who Account) (bool, error) {
		return p.IsMember(ctx, 7, "acme", who)
	},
	"team": func(p *People, ctx context.Context, who Account) (bool, error) {
		return p.IsTeamMember(ctx, 7, "acme", "core", who)
	},
}

func TestPeople(t *testing.T) {
	alice := Account{ID: 1, Login: "alice"}
	tests := []struct {
		name string
		gh   *peopleGitHub
		want bool
		// fails is a question that cannot be answered.
		fails bool
		// renamed is the new login passed on, if any.
		renamed string
		// permission and membership are the calls made. A question about a team
		// makes those of membership, and then one with teamLogin if it is set.
		permission, membership []string
		teamLogin              string
	}{
		{
			name:       "current login",
			gh:         &peopleGitHub{accounts: map[string]int64{"alice": 1}, may: map[int64]bool{1: true}},
			want:       true,
			permission: []string{"permission alice"},
			membership: []string{"membership alice"},
			teamLogin:  "alice",
		},
		{
			name:       "current login, and the answer is no",
			gh:         &peopleGitHub{accounts: map[string]int64{"alice": 1}},
			permission: []string{"permission alice"},
			membership: []string{"membership alice", "user"},
		},
		{
			name:       "the login in another case, and the answer is no",
			gh:         &peopleGitHub{accounts: map[string]int64{"Alice": 1}},
			renamed:    "Alice",
			permission: []string{"permission alice", "user"},
			membership: []string{"membership alice", "user"},
		},
		{
			name:       "renamed, and nobody has the old login",
			gh:         &peopleGitHub{accounts: map[string]int64{"alicia": 1}, may: map[int64]bool{1: true}},
			want:       true,
			renamed:    "alicia",
			permission: []string{"permission alice", "user", "permission alicia"},
			membership: []string{"membership alice", "user", "membership alicia"},
			teamLogin:  "alicia",
		},
		{
			name:       "renamed, and the answer is no",
			gh:         &peopleGitHub{accounts: map[string]int64{"alicia": 1}},
			renamed:    "alicia",
			permission: []string{"permission alice", "user", "permission alicia"},
			membership: []string{"membership alice", "user", "membership alicia"},
		},
		{
			name:       "someone else has the old login, and they may",
			gh:         &peopleGitHub{accounts: map[string]int64{"alicia": 1, "alice": 2}, may: map[int64]bool{2: true}},
			renamed:    "alicia",
			permission: []string{"permission alice", "user", "permission alicia"},
			membership: []string{"membership alice", "user", "membership alicia"},
		},
		{
			name:       "someone else has the old login, and only the account may",
			gh:         &peopleGitHub{accounts: map[string]int64{"alicia": 1, "alice": 2}, may: map[int64]bool{1: true}},
			want:       true,
			renamed:    "alicia",
			permission: []string{"permission alice", "user", "permission alicia"},
			membership: []string{"membership alice", "user", "membership alicia"},
			teamLogin:  "alicia",
		},
		{
			name:       "the account is not given for its ID, and nobody has the login",
			gh:         &peopleGitHub{may: map[int64]bool{1: true}},
			permission: []string{"permission alice", "user"},
			membership: []string{"membership alice", "user"},
		},
		{
			name:       "the account is not given for its ID, and someone else has the login",
			gh:         &peopleGitHub{accounts: map[string]int64{"alice": 2}, may: map[int64]bool{1: true, 2: true}},
			permission: []string{"permission alice", "user"},
			membership: []string{"membership alice", "user"},
		},
		{
			name:       "the account is not given for its ID, and its login is current",
			gh:         &peopleGitHub{accounts: map[string]int64{"alice": 1}, hidden: map[int64]bool{1: true}, may: map[int64]bool{1: true}},
			want:       true,
			permission: []string{"permission alice"},
			membership: []string{"membership alice"},
			teamLogin:  "alice",
		},
		{
			name:       "the answer names another account twice",
			gh:         &peopleGitHub{accounts: map[string]int64{"alice": 1}, may: map[int64]bool{1: true, 2: true}, answers: []int64{2, 2}},
			fails:      true,
			permission: []string{"permission alice", "user", "permission alice"},
			membership: []string{"membership alice", "user", "membership alice"},
		},
		{
			name:       "the answer names another account once",
			gh:         &peopleGitHub{accounts: map[string]int64{"alice": 1}, may: map[int64]bool{1: true, 2: true}, answers: []int64{2, 1}},
			want:       true,
			permission: []string{"permission alice", "user", "permission alice"},
			membership: []string{"membership alice", "user", "membership alice"},
			teamLogin:  "alice",
		},
		{
			name:       "the answer names no account",
			gh:         &peopleGitHub{accounts: map[string]int64{"alice": 1}, may: map[int64]bool{0: true, 1: true}, answers: []int64{0, 0}},
			fails:      true,
			permission: []string{"permission alice", "user", "permission alice"},
			membership: []string{"membership alice", "user", "membership alice"},
		},
		{
			name:       "the read by ID fails",
			gh:         &peopleGitHub{accounts: map[string]int64{"alicia": 1}, may: map[int64]bool{1: true}, readErr: errors.New("down")},
			fails:      true,
			permission: []string{"permission alice", "user"},
			membership: []string{"membership alice", "user"},
		},
	}
	for _, tt := range tests {
		for name, question := range questions {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				gh := &peopleGitHub{accounts: tt.gh.accounts, hidden: tt.gh.hidden, may: tt.gh.may, answers: tt.gh.answers, readErr: tt.gh.readErr}
				var renamed string
				p := NewPeople(gh, slog.New(slog.DiscardHandler), func(_ context.Context, id int64, login string) {
					if id != 1 {
						t.Errorf("a new login for account %d", id)
					}
					renamed += login
				})
				got, err := question(p, context.Background(), alice)
				if got != tt.want || (err != nil) != tt.fails {
					t.Errorf("answer %v, err %v", got, err)
				}
				if renamed != tt.renamed {
					t.Errorf("new login %q, want %q", renamed, tt.renamed)
				}
				want := tt.permission
				if name != "permission" {
					want = tt.membership
				}
				if name == "team" && tt.teamLogin != "" {
					want = append(append([]string{}, want...), "team "+tt.teamLogin)
				}
				if !reflect.DeepEqual(gh.calls, want) {
					t.Errorf("calls %q, want %q", gh.calls, want)
				}
			})
		}
	}
}

// An account whose login is not known is read by its ID, and no question is asked
// without a login.
func TestPeopleWithNoLogin(t *testing.T) {
	who := Account{ID: 1}
	for what, question := range questions {
		for _, tt := range []struct {
			name string
			gh   *peopleGitHub
			want bool
			// asks is whether a question follows the read.
			asks, fails bool
		}{
			{"yes", &peopleGitHub{accounts: map[string]int64{"alice": 1}, may: map[int64]bool{1: true}}, true, true, false},
			{"no", &peopleGitHub{accounts: map[string]int64{"alice": 1}}, false, true, false},
			{"no account for the ID", &peopleGitHub{accounts: map[string]int64{"bob": 2}, may: map[int64]bool{2: true}}, false, false, false},
			{"the read fails", &peopleGitHub{accounts: map[string]int64{"alice": 1}, readErr: errors.New("no answer")}, false, false, true},
		} {
			got, err := question(NewPeople(tt.gh, slog.New(slog.DiscardHandler), nil), t.Context(), who)
			if got != tt.want || (err != nil) != tt.fails {
				t.Errorf("%s, %s: %v, %v", what, tt.name, got, err)
			}
			if len(tt.gh.calls) == 0 || tt.gh.calls[0] != "user" || (len(tt.gh.calls) > 1) != tt.asks {
				t.Errorf("%s, %s: calls %q", what, tt.name, tt.gh.calls)
			}
		}
	}
}

// An organisation's member who is not in the team is not a member of the team.
func TestPeopleNotInTeam(t *testing.T) {
	gh := &peopleGitHub{accounts: map[string]int64{"alice": 1}, may: map[int64]bool{1: true}}
	p := NewPeople(notInTeam{gh}, slog.New(slog.DiscardHandler), nil)
	if got, err := p.IsTeamMember(context.Background(), 7, "acme", "core", Account{ID: 1, Login: "alice"}); err != nil || got {
		t.Errorf("answer %v, err %v", got, err)
	}
}

type notInTeam struct{ *peopleGitHub }

func (notInTeam) TeamMember(context.Context, int64, string, string, string) (bool, error) {
	return false, nil
}

// Questions asked at once share one read by ID, and a later one starts with the
// login it gave.
func TestPeopleReadOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := &peopleGitHub{accounts: map[string]int64{"alicia": 1}, may: map[int64]bool{1: true}, readTakes: time.Second}
		renamed := 0
		p := NewPeople(gh, slog.New(slog.DiscardHandler), func(context.Context, int64, string) { renamed++ })
		who := Account{ID: 1, Login: "alice"}
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if got, err := p.CanRead(t.Context(), 7, "acme", "api", who); err != nil || !got {
					t.Errorf("answer %v, err %v", got, err)
				}
			})
		}
		wg.Wait()
		if n := gh.reads(); n != 1 || renamed != 1 {
			t.Errorf("%d reads by ID, %d new logins passed on", n, renamed)
		}
		gh.calls = nil
		if got, err := p.IsMember(t.Context(), 7, "acme", who); err != nil || !got {
			t.Errorf("answer %v, err %v", got, err)
		}
		if !reflect.DeepEqual(gh.calls, []string{"membership alicia"}) {
			t.Errorf("a later question made the calls %q", gh.calls)
		}
	})
}

// blind is GitHub as an installation 8 that finds nothing: no account by its ID,
// and no membership.
type blind struct{ *peopleGitHub }

func (b blind) UserByID(ctx context.Context, installation, id int64) (Account, bool, error) {
	if installation == 8 {
		b.called("user")
		return Account{}, false, nil
	}
	return b.peopleGitHub.UserByID(ctx, installation, id)
}

func (b blind) Membership(ctx context.Context, installation int64, org, login string) (bool, int64, error) {
	if installation == 8 {
		return false, 0, &Error{Status: http.StatusNotFound}
	}
	return b.peopleGitHub.Membership(ctx, installation, org, login)
}

// That one installation is not given an account does not decide for another.
func TestPeopleAnotherInstallation(t *testing.T) {
	gh := &peopleGitHub{accounts: map[string]int64{"alicia": 1}, may: map[int64]bool{1: true}}
	p := NewPeople(blind{gh}, slog.New(slog.DiscardHandler), nil)
	who := Account{ID: 1, Login: "alice"}
	for _, tt := range []struct {
		installation int64
		want         bool
	}{{8, false}, {7, true}, {8, false}} {
		if got, err := p.IsMember(context.Background(), tt.installation, "acme", who); err != nil || got != tt.want {
			t.Errorf("installation %d: answer %v, err %v", tt.installation, got, err)
		}
	}
	if n := gh.reads(); n != 2 {
		t.Errorf("%d reads by ID, want one for each installation until the account is found", n)
	}
}

// A read by ID that GitHub never answers ends.
func TestPeopleReadHasALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewPeople(&peopleGitHub{readTakes: time.Hour}, slog.New(slog.DiscardHandler), nil)
		began := time.Now()
		if _, err := p.CanRead(t.Context(), 7, "acme", "api", Account{ID: 1, Login: "alice"}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err %v", err)
		}
		if took := time.Since(began); took != personLimit {
			t.Errorf("gave up after %v", took)
		}
	})
}

// A read by ID that failed is made again for the next question.
func TestPeopleReadAgainAfterFailure(t *testing.T) {
	gh := &peopleGitHub{accounts: map[string]int64{"alicia": 1}, may: map[int64]bool{1: true}, readErr: errors.New("down")}
	p := NewPeople(gh, slog.New(slog.DiscardHandler), nil)
	who := Account{ID: 1, Login: "alice"}
	if _, err := p.CanRead(context.Background(), 7, "acme", "api", who); err == nil {
		t.Fatal("no error")
	}
	gh.readErr = nil
	if got, err := p.CanRead(context.Background(), 7, "acme", "api", who); err != nil || !got {
		t.Errorf("answer %v, err %v", got, err)
	}
}

// An operation that runs out of time during the read by ID gets an error, and the
// new login is still passed on.
func TestPeopleReadOutlivesTheOperation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := &peopleGitHub{accounts: map[string]int64{"alicia": 1}, readTakes: 3 * time.Second}
		renamed := make(chan string, 1)
		p := NewPeople(gh, slog.New(slog.DiscardHandler), func(ctx context.Context, _ int64, login string) {
			if ctx.Err() != nil {
				t.Errorf("the context has ended: %v", ctx.Err())
			}
			renamed <- login
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if got, err := p.CanRead(ctx, 7, "acme", "api", Account{ID: 1, Login: "alice"}); !errors.Is(err, context.DeadlineExceeded) || got {
			t.Errorf("answer %v, err %v", got, err)
		}
		if len(renamed) != 0 {
			t.Errorf("new login %q before the read ended", <-renamed)
		}
		if login := <-renamed; login != "alicia" {
			t.Errorf("new login %q", login)
		}
	})
}

// An account that GitHub does not give for its ID is logged, once.
func TestPeopleLogsMissingAccount(t *testing.T) {
	var buf bytes.Buffer
	p := NewPeople(&peopleGitHub{}, slog.New(slog.NewTextHandler(&buf, nil)), nil)
	for range 2 {
		if got, err := p.CanRead(context.Background(), 7, "acme", "api", Account{ID: 1, Login: "alice"}); err != nil || got {
			t.Errorf("answer %v, err %v", got, err)
		}
	}
	if n := strings.Count(buf.String(), "github_user_id=1 github_login=alice"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, buf.String())
	}
}
