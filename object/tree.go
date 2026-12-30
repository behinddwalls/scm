package object

import (
	"encoding/binary"
	"slices"
	"strings"
	"unicode/utf8"
)

// Mode says what a tree entry is.
type Mode byte

const (
	ModeFile       Mode = 1
	ModeExecutable Mode = 2
	ModeSymlink    Mode = 3 // the blob holds the link's target
	ModeDir        Mode = 4 // the ID names a tree
)

func (m Mode) valid() bool { return m >= ModeFile && m <= ModeDir }

// Entry is one name in a directory.
type Entry struct {
	Name string
	Mode Mode
	ID   ID
}

// Tree is one directory. Entries are sorted by the bytes of their names.
type Tree struct {
	Entries []Entry
}

const (
	maxNameLen = 255
	maxPathLen = 4096
)

// reservedNames can't appear anywhere in a repository. A checkout keeps its own
// state in .scm. A repository that held a .git directory could make git run a
// program of the repository's choosing on the machine that checks it out.
var reservedNames = []string{".scm", ".git"}

// ValidateName checks a single file or directory name.
func ValidateName(name string) error {
	switch {
	case name == "":
		return invalidf("empty name")
	case len(name) > maxNameLen:
		return invalidf("name is longer than %d bytes", maxNameLen)
	case name == "." || name == "..":
		return invalidf("name %q is not allowed", name)
	case slices.ContainsFunc(reservedNames, func(r string) bool { return strings.EqualFold(name, r) }):
		return invalidf("name %q is reserved", name)
	case strings.ContainsAny(name, "/\x00"):
		return invalidf("name %q contains a slash or a zero byte", name)
	case !utf8.ValidString(name):
		return invalidf("name %q is not UTF-8", name)
	}
	return nil
}

// ValidatePath checks a slash-separated path relative to the repository root.
func ValidatePath(path string) error {
	if len(path) > maxPathLen {
		return invalidf("path is longer than %d bytes", maxPathLen)
	}
	for name := range strings.SplitSeq(path, "/") {
		if err := ValidateName(name); err != nil {
			return err
		}
	}
	return nil
}

func (t Tree) validate() error {
	for i, e := range t.Entries {
		if err := ValidateName(e.Name); err != nil {
			return err
		}
		if i > 0 && t.Entries[i-1].Name >= e.Name {
			return invalidf("entry %q is out of order or repeated", e.Name)
		}
		if !e.Mode.valid() {
			return invalidf("entry %q has unknown mode %d", e.Name, e.Mode)
		}
		if e.ID.IsZero() {
			return invalidf("entry %q has no ID", e.Name)
		}
	}
	return nil
}

// Encode returns the tree's ID and canonical encoding, or an error if the
// tree is not valid.
func (t Tree) Encode() (ID, []byte, error) {
	if err := t.validate(); err != nil {
		return ID{}, nil, err
	}
	b := []byte{encodingVersion}
	b = binary.AppendUvarint(b, uint64(len(t.Entries)))
	for _, e := range t.Entries {
		b = append(b, byte(e.Mode))
		b = appendString(b, e.Name)
		b = appendID(b, e.ID)
	}
	return Sum(KindTree, b), b, nil
}

// DecodeTree reads a tree. It accepts only what Encode produces.
func DecodeTree(b []byte) (Tree, error) {
	d := &decoder{b: b}
	d.version()
	var t Tree
	for range d.count(2 + idSize) {
		t.Entries = append(t.Entries, Entry{Mode: Mode(d.byte()), Name: d.string(), ID: d.id()})
		if d.err != nil {
			break
		}
	}
	d.end()
	if d.err != nil {
		return Tree{}, d.err
	}
	if err := t.validate(); err != nil {
		return Tree{}, err
	}
	return t, nil
}
