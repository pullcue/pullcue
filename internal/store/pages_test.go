// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/installpages"
)

// The install page has the statement that creates the table, for a database team
// that creates it itself.
func TestInstallPageCreateTable(t *testing.T) {
	page := installpages.Read(t, "datastore-postgres.md")
	var found []string
	for _, block := range page.CodeBlocks("sql") {
		if strings.Contains(block, "CREATE TABLE") {
			found = append(found, block)
		}
	}
	if want := postgresCreateTable + ";"; len(found) != 1 || found[0] != want {
		t.Errorf("%s has the statements\n%s\nand PullCue runs\n%s", page.Path(), strings.Join(found, "\n\n"), want)
	}
}
