package workflow

import (
	"strings"

	"github.com/aymanbagabas/go-udiff"
)

// Lines that mark a conflict, as in git, so that editors recognize them.
const (
	markOurs   = "<<<<<<< "
	markMiddle = "=======\n"
	markTheirs = ">>>>>>> "
)

// merge combines two edited versions of a text. Where both changed the same or
// neighbouring lines in different ways, the result has both versions between
// markers, and conflict is true.
func merge(base, ours, theirs, oursName, theirsName string) (merged string, conflict bool) {
	a, b := udiff.Lines(base, ours), udiff.Lines(base, theirs)
	var out strings.Builder
	pos := 0 // base is merged up to here
	for len(a) > 0 || len(b) > 0 {
		// Collect a stretch of the base that no other edit touches.
		start := len(base)
		if len(a) > 0 {
			start = min(start, a[0].Start)
		}
		if len(b) > 0 {
			start = min(start, b[0].Start)
		}
		end := start
		i, j := 0, 0
		for {
			if i < len(a) && a[i].Start <= end {
				end = max(end, a[i].End)
				i++
			} else if j < len(b) && b[j].Start <= end {
				end = max(end, b[j].End)
				j++
			} else {
				break
			}
		}
		out.WriteString(base[pos:start])
		oursPart, theirsPart := edited(base, start, end, a[:i]), edited(base, start, end, b[:j])
		switch {
		case j == 0 || oursPart == theirsPart:
			out.WriteString(oursPart)
		case i == 0:
			out.WriteString(theirsPart)
		default:
			conflict = true
			out.WriteString(markOurs + oursName + "\n" + fullLines(oursPart) + markMiddle + fullLines(theirsPart) + markTheirs + theirsName + "\n")
		}
		a, b, pos = a[i:], b[j:], end
	}
	out.WriteString(base[pos:])
	return out.String(), conflict
}

// edited returns part of the base with the edits inside it applied.
func edited(base string, start, end int, edits []udiff.Edit) string {
	var out strings.Builder
	for _, e := range edits {
		out.WriteString(base[start:e.Start] + e.New)
		start = e.End
	}
	out.WriteString(base[start:end])
	return out.String()
}

func fullLines(s string) string {
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}

// hasMarkers reports whether a text still has the marks that merge leaves.
func hasMarkers(text string) bool {
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, markOurs) || strings.HasPrefix(line, markTheirs) {
			return true
		}
	}
	return false
}
