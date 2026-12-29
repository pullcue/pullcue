// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/pullcue/pullcue/internal/installpages"
)

// knownVariables returns the values of the package's Var constants, the
// variables PullCue reads, by reading the package's own source.
func knownVariables(t *testing.T) []string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot find this test's source file")
	}
	fset := token.NewFileSet()
	files, err := filepath.Glob(filepath.Join(filepath.Dir(file), "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var vars []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if !strings.HasPrefix(id.Name, "Var") || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("%s is not a string literal", id.Name)
					}
					v, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					vars = append(vars, v)
				}
			}
		}
	}
	if len(vars) == 0 {
		t.Fatal("found no Var constants")
	}
	return vars
}

// withFileForm returns the variables that Load also reads from a file named
// by NAME_FILE, found by naming a file that does not exist.
func withFileForm(t *testing.T, vars []string) []string {
	t.Helper()
	var with []string
	for _, v := range vars {
		_, _, err := Load(t.TempDir(), []string{v + fileSuffix + "=no-such-file"})
		if err != nil && strings.Contains(err.Error(), v+fileSuffix) {
			with = append(with, v)
		}
	}
	return with
}

// The variable tables on configuration.md list every variable PullCue reads,
// and no other.
func TestConfigurationPageVariables(t *testing.T) {
	page := installpages.Read(t, "configuration.md")
	tables := page.Section(t, "Variables").TablesHeaded("Variable")
	if len(tables) == 0 {
		t.Fatalf("%s has no table headed Variable under \"Variables\"", page.Path())
	}
	var listed []string
	for _, tb := range tables {
		for _, row := range tb.Rows {
			listed = append(listed, installpages.CodeSpans(row[0])...)
		}
	}
	onlyPage, onlyCode := installpages.Differences(listed, knownVariables(t))
	for _, v := range onlyPage {
		t.Errorf("%s's variable tables list %s, and config reads no such variable", page.Path(), v)
	}
	for _, v := range onlyCode {
		t.Errorf("config reads %s, and %s's variable tables do not list it", v, page.Path())
	}
}

// The list under "Secrets from files" names each variable that config also
// reads from a file, and those are the variables the tables mark as
// secrets.
func TestConfigurationPageSecretFiles(t *testing.T) {
	page := installpages.Read(t, "configuration.md")
	withFile := withFileForm(t, knownVariables(t))

	var listed []string
	for _, line := range strings.Split(page.Section(t, "Secrets from files").Text, "\n") {
		if item, ok := strings.CutPrefix(line, "- "); ok {
			for _, span := range installpages.CodeSpans(item) {
				name, ok := strings.CutSuffix(span, fileSuffix)
				if !ok {
					t.Errorf("%s's list under \"Secrets from files\" has %s, which does not end in %s", page.Path(), span, fileSuffix)
					continue
				}
				listed = append(listed, name)
			}
		}
	}
	onlyPage, onlyCode := installpages.Differences(listed, withFile)
	for _, v := range onlyPage {
		t.Errorf("%s lists %s%s under \"Secrets from files\", and config does not read %s from a file", page.Path(), v, fileSuffix, v)
	}
	for _, v := range onlyCode {
		t.Errorf("config reads %s from the file %s%s names, and %s does not list %s%s under \"Secrets from files\"", v, v, fileSuffix, page.Path(), v, fileSuffix)
	}

	var secrets []string
	for _, tb := range page.Section(t, "Variables").TablesHeaded("Variable") {
		col := tb.Column("Secret")
		if col < 0 {
			continue
		}
		for _, row := range tb.Rows {
			if row[col] == "Yes" {
				secrets = append(secrets, installpages.CodeSpans(row[0])...)
			}
		}
	}
	onlyPage, onlyCode = installpages.Differences(secrets, withFile)
	for _, v := range onlyPage {
		t.Errorf("%s marks %s as a secret, and config does not read it from a file, though the page says each secret can be", page.Path(), v)
	}
	for _, v := range onlyCode {
		t.Errorf("config reads %s from a file, and %s does not mark it as a secret", v, page.Path())
	}
}
