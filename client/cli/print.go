package cli

import (
	"strings"
	"unicode"
)

// printable replaces control characters, which could otherwise change what a
// terminal shows. Names and messages come from whoever wrote the changeset.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

// printablePath is for text that has to stay on one line.
func printablePath(p string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return unicode.ReplacementChar
		}
		return r
	}, p)
}

func person(name, email string) string {
	s := name
	if email != "" {
		s = strings.TrimSpace(name + " <" + email + ">")
	}
	if s == "" {
		return "(unknown)"
	}
	return printablePath(s)
}
