// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"strings"
)

// parseEnvFile reads the env file format: KEY=value lines, # comments and
// blank lines. There is no quoting, no export and no expansion. The value is
// everything after the first =, with a trailing carriage return removed. A
// later line for the same key replaces an earlier one. Errors name the file
// and the line number, never the line's content, since the line may hold a
// secret.
func parseEnvFile(name string, data []byte) (map[string]string, error) {
	vars := make(map[string]string)
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s, line %d: expected KEY=value", name, i+1)
		}
		if !validName(key) {
			return nil, fmt.Errorf("%s, line %d: the variable name is not valid", name, i+1)
		}
		vars[key] = value
	}
	return vars, nil
}

// validName reports whether s is a variable name: a letter or underscore,
// then letters, digits and underscores.
func validName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
