package command

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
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

// printChangeset writes what log and show have in common.
func printChangeset(w io.Writer, c *scmv1.Changeset) {
	a := c.GetAuthor()
	zone := time.FixedZone("", int(a.GetOffsetMinutes())*60)
	fmt.Fprintf(w, "changeset %s\n", printablePath(c.GetId()))
	fmt.Fprintf(w, "Author: %s\n", person(a.GetName(), a.GetEmail()))
	fmt.Fprintf(w, "Date:   %s\n\n", time.Unix(a.GetUnixSeconds(), 0).In(zone).Format("Mon Jan 2 15:04:05 2006 -0700"))
	for line := range strings.Lines(strings.TrimSpace(c.GetMessage())) {
		fmt.Fprintf(w, "    %s\n", printable(strings.TrimRight(line, "\r\n")))
	}
}
