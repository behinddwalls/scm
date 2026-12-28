package object

import (
	"bytes"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"
)

var (
	fileID = Sum(KindBlob, []byte("hello\n"))
	treeID = Sum(KindTree, []byte("placeholder"))
)

func sampleTree() Tree {
	return Tree{Entries: []Entry{
		{Name: "README", Mode: ModeFile, ID: fileID},
		{Name: "bin", Mode: ModeDir, ID: treeID},
		{Name: "link", Mode: ModeSymlink, ID: fileID},
		{Name: "run", Mode: ModeExecutable, ID: fileID},
	}}
}

func sampleChangeset() Changeset {
	return Changeset{
		Parents: []ID{Sum(KindChangeset, []byte("parent"))},
		Tree:    treeID,
		Changes: []Change{
			{Path: "bin/run", Mode: ModeExecutable, ID: fileID},
			{Path: "old.txt", Deleted: true},
		},
		Author:    Signature{Name: "Ada", Email: "ada@example.com", Unix: 1700000000, OffsetMinutes: 330},
		Committer: Signature{Name: "Grace", Email: "grace@example.com", Unix: -5, OffsetMinutes: -480},
		Message:   "Add run\n",
		Labels:    map[string]string{"git-commit": "abc", "a": ""},
	}
}

// TestFixedIDs pins the encoding. If it fails, existing repositories can no
// longer be read, so the encoding version must change instead of these values.
func TestFixedIDs(t *testing.T) {
	tree, _, err := sampleTree().Encode()
	if err != nil {
		t.Fatal(err)
	}
	empty, _, err := Tree{}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	changeset, _, err := sampleChangeset().Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		id   ID
		want string
	}{
		{"blob", fileID, "sha256-8b750cc3bfad8fd36b8da7e83205ed87b1994d8a90b194c113d0d9226282bef0"},
		{"tree", tree, "sha256-b82d0a1b47fd7b885f1c7d4f4b6db1e772564ef3b4ed1b27164b777670e84fff"},
		{"empty tree", empty, "sha256-264e57ae06bd0e70cab3593d6db0939df6ad8f59ed9f8e424d6a9d18b90bb95f"},
		{"changeset", changeset, "sha256-d7d04e6d471c1be97d4a671330055f142f34bf8dd9b98cc026585e4a21dce4a9"},
	} {
		if got := tt.id.String(); got != tt.want {
			t.Errorf("%s ID is %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestID(t *testing.T) {
	got, err := ParseID(fileID.String())
	if err != nil || got != fileID {
		t.Errorf("ParseID returned %v, %v", got, err)
	}
	if Sum(KindBlob, []byte("x")) == Sum(KindTree, []byte("x")) {
		t.Error("a blob and a tree with the same bytes share an ID")
	}
	h := NewHasher(KindBlob)
	h.Write([]byte("hel"))
	h.Write([]byte("lo\n"))
	if h.ID() != fileID {
		t.Error("hashing in pieces gives another ID")
	}
	digits := strings.TrimPrefix(fileID.String(), "sha256-")
	for _, s := range []string{"", digits, "sha256-", "sha256-" + digits[1:], "sha256-" + digits + "00", "sha256-" + strings.ToUpper(digits), "sha256-" + strings.Repeat("zz", 32)} {
		if _, err := ParseID(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseID(%q) returned %v, want ErrInvalid", s, err)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	for _, want := range []Tree{{}, sampleTree()} {
		_, b, err := want.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := DecodeTree(b); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, %v\nwant %+v", got, err, want)
		}
	}
	for _, want := range []Changeset{{Tree: treeID}, sampleChangeset()} {
		_, b, err := want.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := DecodeChangeset(b); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, %v\nwant %+v", got, err, want)
		}
	}
}

func TestInvalidTrees(t *testing.T) {
	entry := func(name string) Entry { return Entry{Name: name, Mode: ModeFile, ID: fileID} }
	for name, tree := range map[string]Tree{
		"unsorted":      {Entries: []Entry{entry("b"), entry("a")}},
		"repeated":      {Entries: []Entry{entry("a"), entry("a")}},
		"no mode":       {Entries: []Entry{{Name: "a", ID: fileID}}},
		"unknown mode":  {Entries: []Entry{{Name: "a", Mode: 9, ID: fileID}}},
		"no ID":         {Entries: []Entry{{Name: "a", Mode: ModeFile}}},
		"slash in name": {Entries: []Entry{entry("a/b")}},
	} {
		if _, _, err := tree.Encode(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Encode returned %v, want ErrInvalid", name, err)
		}
	}
}

func TestInvalidChangesets(t *testing.T) {
	for name, edit := range map[string]func(*Changeset){
		"no tree":           func(c *Changeset) { c.Tree = ID{} },
		"empty parent":      func(c *Changeset) { c.Parents = []ID{{}} },
		"unsorted changes":  func(c *Changeset) { c.Changes[0], c.Changes[1] = c.Changes[1], c.Changes[0] },
		"directory change":  func(c *Changeset) { c.Changes[0].Mode = ModeDir },
		"deleted with ID":   func(c *Changeset) { c.Changes[1].ID = fileID },
		"change without ID": func(c *Changeset) { c.Changes[0].ID = ID{} },
		"unsafe path":       func(c *Changeset) { c.Changes[0].Path = "a/../b" },
		"bad time zone":     func(c *Changeset) { c.Author.OffsetMinutes = 100 * 60 },
		"message encoding":  func(c *Changeset) { c.Message = "\xff" },
		"empty label":       func(c *Changeset) { c.Labels[""] = "x" },
	} {
		c := sampleChangeset()
		edit(&c)
		if _, _, err := c.Encode(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Encode returned %v, want ErrInvalid", name, err)
		}
	}
}

func TestChangesInsideEachOther(t *testing.T) {
	file := func(path string) Change { return Change{Path: path, Mode: ModeFile, ID: fileID} }
	gone := func(path string) Change { return Change{Path: path, Deleted: true} }
	for _, tt := range []struct {
		name    string
		changes []Change
		valid   bool
	}{
		// "a-b" sorts between the other two.
		{"file replaced by a directory", []Change{gone("a"), file("a-b"), file("a/b/c")}, true},
		{"directory replaced by a file", []Change{file("a"), file("a-b"), gone("a/b/c")}, true},
		{"both added", []Change{file("a"), file("a-b"), file("a/b/c")}, false},
		{"both deleted", []Change{gone("a"), file("a-b"), gone("a/b/c")}, false},
	} {
		c := sampleChangeset()
		c.Changes = tt.changes
		if _, _, err := c.Encode(); (err == nil) != tt.valid {
			t.Errorf("%s: Encode returned %v", tt.name, err)
		}
	}
}

func TestValidatePath(t *testing.T) {
	for _, p := range []string{"a", "a/b.c", "...", "a b", "é", ".scmignore", ".gitignore", `a\b`} {
		if err := ValidatePath(p); err != nil {
			t.Errorf("ValidatePath(%q): %v", p, err)
		}
	}
	for _, p := range []string{"", "/a", "a/", "a//b", ".", "..", "a/./b", "../a", ".scm", "a/.SCM/b", ".git", "a/.Git", "a\x00", "\xff", strings.Repeat("a", 256), strings.Repeat("a/", 2100) + "a"} {
		if err := ValidatePath(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("ValidatePath(%.20q) returned %v, want ErrInvalid", p, err)
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	_, good, err := sampleTree().Encode()
	if err != nil {
		t.Fatal(err)
	}
	for n := range len(good) {
		if _, err := DecodeTree(good[:n]); !errors.Is(err, ErrInvalid) {
			t.Fatalf("decoding the first %d bytes returned %v, want ErrInvalid", n, err)
		}
	}
	for name, input := range map[string]string{
		"extra byte":      hex.EncodeToString(good) + "00",
		"unknown version": "0200",
		"long integer":    "018000",             // zero written in two bytes
		"huge count":      "01ffffffffffffff7f", // must not allocate
	} {
		b, err := hex.DecodeString(input)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeTree(b); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
}

// The fuzz tests check that anything a decoder accepts encodes back to the
// same bytes, so that no object can have two IDs.

func FuzzDecodeTree(f *testing.F) {
	_, b, _ := sampleTree().Encode()
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		tree, err := DecodeTree(b)
		if err != nil {
			return
		}
		if _, again, err := tree.Encode(); err != nil || !bytes.Equal(again, b) {
			t.Errorf("%x decoded, then encoded as %x, %v", b, again, err)
		}
	})
}

func FuzzDecodeChangeset(f *testing.F) {
	_, b, _ := sampleChangeset().Encode()
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		c, err := DecodeChangeset(b)
		if err != nil {
			return
		}
		if _, again, err := c.Encode(); err != nil || !bytes.Equal(again, b) {
			t.Errorf("%x decoded, then encoded as %x, %v", b, again, err)
		}
	})
}
