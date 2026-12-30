// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pullcue/pullcue/internal/store"
)

// source is the code of the packages in directories beside this one, without their
// tests.
func source(t *testing.T, dirs ...string) []ast.Node {
	t.Helper()
	var files []ast.Node
	for _, dir := range dirs {
		names, err := filepath.Glob(filepath.Join("..", dir, "*.go"))
		if err != nil || len(names) == 0 {
			t.Fatalf("no code in %s: %v", dir, err)
		}
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
	}
	return files
}

// find gives what pick finds in each node of the code, sorted and each once.
func find(in []ast.Node, pick func(ast.Node) []string) []string {
	var found []string
	for _, n := range in {
		ast.Inspect(n, func(n ast.Node) bool {
			found = append(found, pick(n)...)
			return true
		})
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// literal is the text of an expression that is a string in quotes.
func literal(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(l.Value)
	return s, err == nil
}

func isNamed(e ast.Expr, names ...string) bool {
	id, ok := e.(*ast.Ident)
	return ok && slices.Contains(names, id.Name)
}

// called picks the strings given as an argument, counted from 0 and without a
// context before the others, to the functions and methods with these names that have
// at least as many arguments as least. An argument that is not a string must be one
// of the variables in passed, which are the parameters of functions that pass a name
// on. Any other could hold a name that the test does not see.
func called(t *testing.T, arg, least int, passed []string, functions ...string) func(ast.Node) []string {
	return func(n ast.Node) []string {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) < least {
			return nil
		}
		sel, isMethod := c.Fun.(*ast.SelectorExpr)
		if !isNamed(c.Fun, functions...) && (!isMethod || !slices.Contains(functions, sel.Sel.Name)) {
			return nil
		}
		args := c.Args
		if isNamed(args[0], "ctx") {
			args = args[1:]
		}
		s, ok := literal(args[arg])
		if !ok {
			if !isNamed(args[arg], passed...) {
				t.Errorf("a call of one of %v is given a name that is not written beside it", functions)
			}
			return nil
		}
		return []string{s}
	}
}

// constants picks the values of the constants that keep accepts.
func constants(keep func(name string, typ ast.Expr) bool) func(ast.Node) []string {
	return func(n ast.Node) []string {
		d, ok := n.(*ast.GenDecl)
		if !ok || d.Tok != token.CONST {
			return nil
		}
		var found []string
		for _, spec := range d.Specs {
			v := spec.(*ast.ValueSpec)
			for i, value := range v.Values {
				if s, ok := literal(value); ok && keep(v.Names[i].Name, v.Type) {
					found = append(found, s)
				}
			}
		}
		return found
	}
}

// function picks what pick finds in the function or method with the name.
func function(name string, pick func(ast.Node) []string) func(ast.Node) []string {
	return func(n ast.Node) []string {
		if f, ok := n.(*ast.FuncDecl); ok && f.Name.Name == name {
			return find([]ast.Node{f.Body}, pick)
		}
		return nil
	}
}

func same(t *testing.T, what string, listed, inCode []string) {
	t.Helper()
	listed = slices.Sorted(slices.Values(listed))
	if len(inCode) == 0 || !slices.Equal(listed, inCode) {
		t.Errorf("%s: counts.go lists\n%q, and the code has\n%q", what, listed, inCode)
	}
}

// The counts that start at 0 are of every name that the code reports, and of no
// other.
func TestCountsListTheCode(t *testing.T) {
	outcomeConstant := constants(func(name string, _ ast.Expr) bool { return strings.HasPrefix(name, "call") })

	github := source(t, "githubapp")
	same(t, "webhook events", webhookEvents, find(github, function("ParseEvent", func(n ast.Node) []string {
		c, ok := n.(*ast.CaseClause)
		if !ok {
			return nil
		}
		var names []string
		for _, e := range c.List {
			if s, ok := literal(e); ok {
				names = append(names, s)
			}
		}
		return names
	})))
	same(t, "webhook outcomes", webhookOutcomes, find(github, called(t, 1, 3, []string{"outcome"}, "observe", "Observe")))

	// The development tool reads single webhooks from GitHub's log. PullCue does not.
	const toolOnly = "get_webhook_delivery"
	if at := uses(t, ".DeliveryAttempt("); len(at) > 0 {
		t.Errorf("PullCue calls %s in %v, so counts.go must list it and this test must not leave it out", toolOnly, at)
	}
	same(t, "GitHub operations, and "+toolOnly, append([]string{toolOnly}, githubOperations...),
		find(github, called(t, 0, 3, []string{"operation", "observed"}, "asApp", "do", "call", "getIfChanged", "query", "queryPart")))
	same(t, "GitHub outcomes", githubOutcomes, find(github, outcomeConstant))

	// Slack's library makes the calls. The error of each names the method that was
	// called, once for every one of the library's functions.
	slack := source(t, "slackapp")
	wrapped := find(slack, called(t, 0, 2, []string{"method"}, "wrap"))
	library := find(slack, func(n ast.Node) []string {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return nil
		}
		f, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		if api, ok := f.X.(*ast.SelectorExpr); !ok || api.Sel.Name != "api" {
			return nil
		}
		return []string{f.Sel.Name}
	})
	if len(library) != len(wrapped) {
		t.Errorf("slackapp uses the library's\n%q, and its errors name\n%q", library, wrapped)
	}
	direct := find(slack, called(t, 0, 3, []string{"method"}, "callWith"))
	same(t, "Slack methods", slackMethods, slices.Sorted(slices.Values(slices.Concat(wrapped, direct))))
	same(t, "Slack outcomes", slackOutcomes, find(slack, outcomeConstant))

	observed := source(t, "store")
	same(t, "store operations", slices.Collect(maps.Keys(storeOutcomes)), find(observed, called(t, 0, 3, nil, "report")))
	all := slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Values(storeOutcomes))...)))
	same(t, "store outcomes", slices.Compact(all), find(observed, function("report", func(n ast.Node) []string {
		if e, ok := n.(ast.Expr); ok {
			if s, ok := literal(e); ok {
				return []string{s}
			}
		}
		return nil
	})))

	same(t, "notification kinds", append([]string{quietKind}, notificationKinds...),
		find(source(t, "records"), constants(func(_ string, typ ast.Expr) bool { return isNamed(typ, "Event") })))
	same(t, "deliveries", deliveries,
		find(source(t, "app"), constants(func(_ string, typ ast.Expr) bool {
			sel, ok := typ.(*ast.SelectorExpr)
			return ok && sel.Sel.Name == "DeliveryName"
		})))
	// The worker keeps the outcome of each entry and item in a slice, or counts it at
	// once.
	queue := source(t, "queue")
	kept := find(queue, func(n ast.Node) []string {
		a, ok := n.(*ast.AssignStmt)
		if !ok || len(a.Lhs) != 1 {
			return nil
		}
		if to, ok := a.Lhs[0].(*ast.IndexExpr); !ok || !isNamed(to.X, "all", "items") {
			return nil
		}
		if s, ok := literal(a.Rhs[0]); ok {
			return []string{s}
		}
		return nil
	})
	counted := find(queue, func(n ast.Node) []string {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) != 2 {
			return nil
		}
		if f, ok := c.Fun.(*ast.SelectorExpr); !ok || f.Sel.Name != "count" {
			return nil
		}
		if s, ok := literal(c.Args[1]); ok {
			return []string{s}
		}
		return nil
	})
	same(t, "notification outcomes", notificationOutcomes, slices.Compact(slices.Sorted(slices.Values(slices.Concat(kept, counted)))))
}

// uses is the files under internal/ that have the text in them.
func uses(t *testing.T, text string) []string {
	t.Helper()
	var at []string
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		code, err := os.ReadFile(path)
		if strings.Contains(string(code), text) {
			at = append(at, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// brokenStore fails at everything.
type brokenStore struct{ store.Store }

var errBroken = errors.New("the store does not answer")

func (brokenStore) Get(context.Context, string) (store.Record, error) {
	return store.Record{}, errBroken
}
func (brokenStore) Put(context.Context, store.Record) (store.Version, error)    { return "", errBroken }
func (brokenStore) Create(context.Context, store.Record) (store.Version, error) { return "", errBroken }
func (brokenStore) Delete(context.Context, string) error                        { return errBroken }
func (brokenStore) List(context.Context, string) ([]store.Record, error)        { return nil, errBroken }
func (brokenStore) Expired(context.Context, time.Time) ([]string, error)        { return nil, errBroken }

// Each operation on the store has the outcomes listed for it, and no others.
func TestStoreOutcomes(t *testing.T) {
	ctx := context.Background()
	got := map[string][]string{}
	observe := func(operation, outcome string, _ time.Duration) {
		if !slices.Contains(got[operation], outcome) {
			got[operation] = append(got[operation], outcome)
		}
	}
	for _, s := range []store.Store{store.NewMemory(), brokenStore{}} {
		s = store.Observed(s, observe)
		r := store.Record{Key: "a", Value: []byte("{}")}
		_, _ = s.Get(ctx, r.Key)
		_ = s.Delete(ctx, r.Key)
		_, _ = s.Create(ctx, r)
		_, _ = s.Create(ctx, r)
		_, _ = s.Get(ctx, r.Key)
		_, _ = s.Put(ctx, r)
		r.Version = "another"
		_, _ = s.Put(ctx, r)
		_, _ = s.List(ctx, "")
		_, _ = s.(store.Expirer).Expired(ctx, time.Now())
	}
	sorted := func(outcomes map[string][]string) map[string][]string {
		all := map[string][]string{}
		for operation, o := range outcomes {
			all[operation] = slices.Sorted(slices.Values(o))
		}
		return all
	}
	if got, want := sorted(got), sorted(storeOutcomes); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the store's outcomes are\n%v, and counts.go lists\n%v", got, want)
	}
}

// Once they are started the counts are served at 0, and nothing else is: a gauge
// would say something untrue, and the histograms are many. Counting adds to them.
func TestStartCounts(t *testing.T) {
	m := New("1.2.3")
	m.StartCounts()
	line := regexp.MustCompile(`^(pullcue_[a-z_]+)(\{.*\})? (\S+)\n$`)
	series := map[string]int{}
	_, body := get(t, m, http.MethodGet, "/metrics")
	for l := range strings.Lines(body) {
		p := line.FindStringSubmatch(l)
		if p == nil || p[1] == "pullcue_build_info" {
			continue
		}
		series[p[1]]++
		if p[3] != "0" {
			t.Errorf("served before anything was counted: %s", l)
		}
	}
	if want := map[string]int{
		"pullcue_webhooks_total":              9*4 - 1 + 2,
		"pullcue_notifications_total":         10*4 + 2,
		"pullcue_github_requests_total":       25 * 4,
		"pullcue_slack_requests_total":        15 * 4,
		"pullcue_store_operations_total":      3*3 + 3*2,
		"pullcue_catchup_notifications_total": 1,
	}; !maps.Equal(series, want) {
		t.Errorf("series %v, want %v", series, want)
	}

	m.Notification("approved", "slack", "refused")
	if _, body := get(t, m, http.MethodGet, "/metrics"); !strings.Contains(body, `pullcue_notifications_total{delivery="slack",kind="approved",outcome="refused"} 1`+"\n") {
		t.Errorf("served after a notification was refused:\n%s", body)
	}
}
