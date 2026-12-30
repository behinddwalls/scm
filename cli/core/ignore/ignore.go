// Package ignore decides which new files to leave out of a commit. It follows
// the rules of .gitignore files, because imported repositories already have
// them.
package ignore

import (
	"bytes"
	"strings"
)

// FileName is the name of the files that hold patterns.
const FileName = ".gitignore"

// Rules is a stack of pattern files, one per directory from the root down. It
// is immutable, so directories side by side can share their parent's rules.
type Rules struct {
	parent   *Rules
	dir      string // "" or a path that ends in a slash
	patterns []pattern
}

// Add returns the rules for a directory whose pattern file has this content.
// The directory is a slash-separated path from the root, which itself is "".
// The rules may be nil.
func (r *Rules) Add(dir string, content []byte) *Rules {
	if dir != "" {
		dir += "/"
	}
	patterns := parse(content)
	if len(patterns) == 0 {
		return r
	}
	return &Rules{parent: r, dir: dir, patterns: patterns}
}

// Match reports whether a path is ignored. As in git, nothing below an
// ignored directory can be brought back, so a caller must check each parent
// directory first and stop at one that is ignored.
func (r *Rules) Match(path string, isDir bool) bool {
	for ; r != nil; r = r.parent {
		rel, ok := strings.CutPrefix(path, r.dir)
		if !ok {
			continue
		}
		for i := len(r.patterns) - 1; i >= 0; i-- { // the last match wins
			if p := r.patterns[i]; p.match(rel, isDir) {
				return !p.negated
			}
		}
	}
	return false
}

type pattern struct {
	negated bool
	dirOnly bool
	// anchored patterns match from the pattern file's own directory. Others
	// match a name at any depth.
	anchored bool
	segments []string // the parts between slashes
}

func parse(content []byte) []pattern {
	content = bytes.TrimPrefix(content, []byte("\ufeff"))
	var patterns []pattern
	for line := range strings.SplitSeq(string(content), "\n") {
		line = trimTrailingSpaces(strings.TrimSuffix(line, "\r"))
		if strings.HasPrefix(line, "#") {
			continue
		}
		var p pattern
		line, p.negated = strings.CutPrefix(line, "!")
		line, p.dirOnly = strings.CutSuffix(line, "/")
		p.anchored = strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		if line == "" {
			continue
		}
		p.segments = strings.Split(line, "/")
		for i, segment := range p.segments {
			if i < len(p.segments)-1 && oddBackslashes(segment) {
				p.segments[i] = segment[:len(segment)-1] // it escaped the slash
			}
			if len(segment) > 2 && strings.Trim(segment, "*") == "" {
				p.segments[i] = anyDepth // git reads "***" the same way
			}
		}
		if last := len(p.segments) - 1; last > 0 && p.segments[last] == anyDepth {
			// "a/**" matches what is inside a, but not a itself.
			p.segments = append(p.segments, "*")
		}
		patterns = append(patterns, p)
	}
	return patterns
}

func oddBackslashes(s string) bool {
	return (len(s)-len(strings.TrimRight(s, `\`)))%2 == 1
}

// trimTrailingSpaces removes the spaces at the end of a line, up to one that
// is escaped with a backslash.
func trimTrailingSpaces(s string) string {
	end := 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s):
			i++
			end = i + 1
		case s[i] != ' ':
			end = i + 1
		}
	}
	return s[:end]
}

func (p pattern) match(path string, isDir bool) bool {
	if p.dirOnly && !isDir {
		return false
	}
	if !p.anchored {
		return matchName(p.segments[0], path[strings.LastIndexByte(path, '/')+1:])
	}
	return matchPath(p.segments, strings.Split(path, "/"))
}

// anyDepth is the pattern segment that stands for any number of directories.
const anyDepth = "**"

// matchPath and matchName both go back only to the latest wildcard after a
// mismatch. That is enough to find any match, and it keeps a hostile pattern
// from taking exponential time.
func matchPath(pattern, path []string) bool {
	p, s := 0, 0
	backP, backS := -1, 0
	for s < len(path) {
		if p < len(pattern) && pattern[p] == anyDepth {
			p++
			backP, backS = p, s
			continue
		}
		if p < len(pattern) && matchName(pattern[p], path[s]) {
			p++
			s++
			continue
		}
		if backP < 0 {
			return false
		}
		backS++
		p, s = backP, backS
	}
	for p < len(pattern) && pattern[p] == anyDepth {
		p++
	}
	return p == len(pattern)
}

// matchName matches one name byte by byte, as git does.
func matchName(pattern, name string) bool {
	p, s := 0, 0
	backP, backS := -1, 0
	for s < len(name) {
		if p < len(pattern) {
			if pattern[p] == '*' {
				p++
				backP, backS = p, s
				continue
			}
			ok, n := matchByte(pattern[p:], name[s])
			if n == 0 {
				return false // a malformed pattern matches nothing
			}
			if ok {
				p += n
				s++
				continue
			}
		}
		if backP < 0 {
			return false
		}
		backS++
		p, s = backP, backS
	}
	return strings.Trim(pattern[p:], "*") == ""
}

// matchByte matches c against the first element of a pattern, which is not a
// star. It also returns the element's length, or 0 if it is malformed.
func matchByte(pattern string, c byte) (bool, int) {
	switch pattern[0] {
	case '?':
		return true, 1
	case '\\':
		if len(pattern) < 2 {
			return false, 0
		}
		return pattern[1] == c, 2
	case '[':
		return matchSet(pattern, c)
	}
	return pattern[0] == c, 1
}

// matchSet matches a set such as [a-z], [!a-z] or [[:digit:]].
func matchSet(pattern string, c byte) (bool, int) {
	i := 1
	negated := i < len(pattern) && (pattern[i] == '!' || pattern[i] == '^')
	if negated {
		i++
	}
	matched := false
	for first := true; ; first = false {
		if i >= len(pattern) {
			return false, 0
		}
		if pattern[i] == ']' && !first {
			return matched != negated, i + 1
		}
		if name, ok := strings.CutPrefix(pattern[i:], "[:"); ok {
			if name, _, ok := strings.Cut(name, ":]"); ok {
				class, known := classes[name]
				if !known {
					return false, 0
				}
				matched = matched || class(c)
				i += len("[:") + len(name) + len(":]")
				continue
			}
		}
		lo, n := setByte(pattern[i:])
		if n == 0 {
			return false, 0
		}
		i += n
		hi := lo
		if i+1 < len(pattern) && pattern[i] == '-' && pattern[i+1] != ']' {
			i++
			if hi, n = setByte(pattern[i:]); n == 0 {
				return false, 0
			}
			i += n
		}
		// As in git, the first byte counts even if the range is backwards.
		matched = matched || c == lo || lo < c && c <= hi
	}
}

// setByte reads one byte of a set, which a backslash may escape.
func setByte(s string) (byte, int) {
	if s[0] != '\\' {
		return s[0], 1
	}
	if len(s) < 2 {
		return 0, 0
	}
	return s[1], 2
}

func between(lo, hi byte) func(byte) bool {
	return func(c byte) bool { return lo <= c && c <= hi }
}

func either(fs ...func(byte) bool) func(byte) bool {
	return func(c byte) bool {
		for _, f := range fs {
			if f(c) {
				return true
			}
		}
		return false
	}
}

var (
	digit = between('0', '9')
	lower = between('a', 'z')
	upper = between('A', 'Z')
	alnum = either(digit, lower, upper)

	classes = map[string]func(byte) bool{
		"alnum":  alnum,
		"alpha":  either(lower, upper),
		"blank":  func(c byte) bool { return c == ' ' || c == '\t' },
		"cntrl":  func(c byte) bool { return c < ' ' || c == 0x7f },
		"digit":  digit,
		"graph":  between('!', '~'),
		"lower":  lower,
		"print":  between(' ', '~'),
		"punct":  func(c byte) bool { return '!' <= c && c <= '~' && !alnum(c) },
		"space":  either(between('\t', '\r'), between(' ', ' ')),
		"upper":  upper,
		"xdigit": either(digit, between('a', 'f'), between('A', 'F')),
	}
)
