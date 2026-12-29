// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package slackapp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/installpages"
)

// The manifest shown on slack-app.md is the one PullCue renders for a
// workspace install.
func TestSlackAppPageManifest(t *testing.T) {
	page := installpages.Read(t, "slack-app.md")
	blocks := page.Section(t, "The manifest").CodeBlocks("json")
	if len(blocks) != 1 {
		t.Fatalf("%s has %d json blocks under \"The manifest\", want 1", page.Path(), len(blocks))
	}
	compareManifest(t, page.Path()+"'s manifest under \"The manifest\"", blocks[0], false)
}

// The page's two Create links are the addresses PullCue makes, for a
// workspace and for an organisation. When one is not, the differences
// between the two manifests are named.
func TestSlackAppPageCreateLinks(t *testing.T) {
	page := installpages.Read(t, "slack-app.md")
	for _, link := range []struct {
		label    string
		orgLevel bool
	}{{"create", false}, {"create-org", true}} {
		where := fmt.Sprintf("%s's link [%s]", page.Path(), link.label)
		onPage, want := page.Reference(t, link.label), CurrentSpec().CreateURL(link.orgLevel)
		if onPage == want {
			continue
		}
		t.Errorf("%s is\n%s\nwant\n%s", where, onPage, want)
		u, err := url.Parse(onPage)
		if err != nil {
			t.Errorf("%s is not an address: %v", where, err)
			continue
		}
		manifest := u.Query().Get("manifest_json")
		if manifest == "" {
			t.Errorf("%s has no manifest_json parameter", where)
			continue
		}
		compareManifest(t, where+", decoded,", manifest, link.orgLevel)
	}
}

// The address for creating the Slack App holds the manifest itself, with
// nothing in it that a browser or Slack could read another way.
func TestCreateURL(t *testing.T) {
	for _, orgLevel := range []bool{false, true} {
		raw := CurrentSpec().CreateURL(orgLevel)
		query, ok := strings.CutPrefix(raw, "https://api.slack.com/apps?new_app=1&manifest_json=")
		if !ok || strings.ContainsAny(query, "+&=#\"' ") {
			t.Errorf("the address is %s", raw)
			continue
		}
		manifest, err := url.PathUnescape(query)
		if err != nil {
			t.Fatal(err)
		}
		compareManifest(t, "the address's manifest", manifest, orgLevel)
	}
}

// The scope table on slack-app.md lists the bot's scopes, no more and no
// fewer.
func TestSlackAppPageScopes(t *testing.T) {
	page := installpages.Read(t, "slack-app.md")
	tables := page.Section(t, "What the Slack App can do").TablesHeaded("Scope")
	if len(tables) != 1 {
		t.Fatalf("%s has %d tables headed Scope under \"What the Slack App can do\", want 1", page.Path(), len(tables))
	}
	var listed []string
	for _, row := range tables[0].Rows {
		listed = append(listed, installpages.CodeSpans(row[0])...)
	}
	onlyPage, onlyCode := installpages.Differences(listed, CurrentSpec().Scopes)
	for _, s := range onlyPage {
		t.Errorf("%s's scope table lists %s, and the bot's scopes in slackapp.CurrentSpec do not include it", page.Path(), s)
	}
	for _, s := range onlyCode {
		t.Errorf("the bot's scopes in slackapp.CurrentSpec include %s, and %s's scope table does not list it", s, page.Path())
	}
}

// compareManifest fails t, naming where, for each difference between a
// manifest on the page, as JSON, and the one PullCue renders.
func compareManifest(t *testing.T, where, pageJSON string, orgLevel bool) {
	t.Helper()
	install := "a workspace install"
	if orgLevel {
		install = "an org-level install"
	}
	var onPage, rendered any
	if err := json.Unmarshal([]byte(pageJSON), &onPage); err != nil {
		t.Errorf("%s is not JSON: %v", where, err)
		return
	}
	raw, err := CurrentSpec().Manifest(orgLevel)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &rendered); err != nil {
		t.Fatal(err)
	}
	if diffs := jsonDiff("", onPage, rendered); len(diffs) > 0 {
		t.Errorf("%s differs from the manifest PullCue renders for %s:\n  %s", where, install, strings.Join(diffs, "\n  "))
	}
}

// jsonDiff lists each place where two decoded JSON values differ, by path.
func jsonDiff(path string, page, code any) []string {
	name := path
	if name == "" {
		name = "the manifest"
	}
	switch p := page.(type) {
	case map[string]any:
		c, ok := code.(map[string]any)
		if !ok {
			break
		}
		keys := make([]string, 0, len(p)+len(c))
		for k := range p {
			keys = append(keys, k)
		}
		for k := range c {
			if _, ok := p[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		var diffs []string
		for _, k := range keys {
			pv, inPage := p[k]
			cv, inCode := c[k]
			sub := strings.TrimPrefix(path+"."+k, ".")
			switch {
			case !inCode:
				diffs = append(diffs, fmt.Sprintf("%s: the page has %s, and PullCue has no such field", sub, show(pv)))
			case !inPage:
				diffs = append(diffs, fmt.Sprintf("%s: the page has no such field, and PullCue has %s", sub, show(cv)))
			default:
				diffs = append(diffs, jsonDiff(sub, pv, cv)...)
			}
		}
		return diffs
	case []any:
		c, ok := code.([]any)
		if !ok || len(p) != len(c) {
			break
		}
		var diffs []string
		for i := range p {
			diffs = append(diffs, jsonDiff(fmt.Sprintf("%s[%d]", path, i), p[i], c[i])...)
		}
		return diffs
	}
	if reflect.DeepEqual(page, code) {
		return nil
	}
	return []string{fmt.Sprintf("%s: the page has %s, and PullCue has %s", name, show(page), show(code))}
}

func show(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
