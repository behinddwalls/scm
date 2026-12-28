package object

import (
	"encoding/binary"
	"maps"
	"slices"
	"unicode/utf8"
)

// Change is one path that differs from the changeset's first parent.
type Change struct {
	Path string
	// Deleted means the path no longer exists. Mode and ID are then zero.
	Deleted bool
	Mode    Mode // never ModeDir: directories exist only through their files
	ID      ID
}

// Signature says who did something, and when.
type Signature struct {
	Name  string
	Email string
	// Unix is the time in seconds since 1970, and OffsetMinutes the time zone
	// it was recorded in, as minutes east of UTC.
	Unix          int64
	OffsetMinutes int
}

// Changeset is one entry in a repository's history.
type Changeset struct {
	// Parents holds the changesets this one follows. The first is the trunk
	// line, and Changes is relative to it. A repository's first changeset has
	// no parents.
	Parents []ID
	// Tree is the whole repository after this changeset, so reading files
	// never means replaying history.
	Tree ID
	// Changes is sorted by the bytes of the paths.
	Changes   []Change
	Author    Signature // who wrote the change
	Committer Signature // who recorded it here
	Message   string
	// Labels holds extra facts, such as the git commit it was imported from.
	Labels map[string]string
}

// maxOffsetMinutes allows any offset git can record, which is wider than real
// time zones are.
const maxOffsetMinutes = 100 * 60

func (s Signature) validate() error {
	if !utf8.ValidString(s.Name) || !utf8.ValidString(s.Email) {
		return invalidf("name or email is not UTF-8")
	}
	if s.OffsetMinutes <= -maxOffsetMinutes || s.OffsetMinutes >= maxOffsetMinutes {
		return invalidf("time zone offset %d is out of range", s.OffsetMinutes)
	}
	return nil
}

func (c Changeset) validate() error {
	for _, p := range c.Parents {
		if p.IsZero() {
			return invalidf("empty parent ID")
		}
	}
	if c.Tree.IsZero() {
		return invalidf("changeset has no tree")
	}
	for i, ch := range c.Changes {
		if err := ValidatePath(ch.Path); err != nil {
			return err
		}
		if i > 0 && c.Changes[i-1].Path >= ch.Path {
			return invalidf("change %q is out of order or repeated", ch.Path)
		}
		if ch.Deleted {
			if ch.Mode != 0 || !ch.ID.IsZero() {
				return invalidf("deleted path %q has a mode or an ID", ch.Path)
			}
			continue
		}
		if !ch.Mode.valid() || ch.Mode == ModeDir {
			return invalidf("change %q has mode %d, which is not a file", ch.Path, ch.Mode)
		}
		if ch.ID.IsZero() {
			return invalidf("change %q has no ID", ch.Path)
		}
	}
	if err := c.Author.validate(); err != nil {
		return err
	}
	if err := c.Committer.validate(); err != nil {
		return err
	}
	if !utf8.ValidString(c.Message) {
		return invalidf("message is not UTF-8")
	}
	for k, v := range c.Labels {
		if k == "" || !utf8.ValidString(k) || !utf8.ValidString(v) {
			return invalidf("label %q is empty or not UTF-8", k)
		}
	}
	return nil
}

func appendSignature(b []byte, s Signature) []byte {
	b = appendString(b, s.Name)
	b = appendString(b, s.Email)
	b = binary.AppendVarint(b, s.Unix)
	return binary.AppendVarint(b, int64(s.OffsetMinutes))
}

func (d *decoder) signature() Signature {
	s := Signature{Name: d.string(), Email: d.string(), Unix: d.varint()}
	offset := d.varint()
	if offset <= -maxOffsetMinutes || offset >= maxOffsetMinutes {
		d.fail("time zone offset %d is out of range", offset)
		return Signature{}
	}
	s.OffsetMinutes = int(offset)
	return s
}

// Encode returns the changeset's canonical encoding, or an error if the
// changeset is not valid.
func (c Changeset) Encode() ([]byte, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	b := []byte{encodingVersion}
	b = binary.AppendUvarint(b, uint64(len(c.Parents)))
	for _, p := range c.Parents {
		b = appendID(b, p)
	}
	b = appendID(b, c.Tree)
	b = binary.AppendUvarint(b, uint64(len(c.Changes)))
	for _, ch := range c.Changes {
		b = append(b, byte(ch.Mode)) // zero marks a deletion
		b = appendString(b, ch.Path)
		if !ch.Deleted {
			b = appendID(b, ch.ID)
		}
	}
	b = appendSignature(b, c.Author)
	b = appendSignature(b, c.Committer)
	b = appendString(b, c.Message)
	b = binary.AppendUvarint(b, uint64(len(c.Labels)))
	for _, k := range slices.Sorted(maps.Keys(c.Labels)) {
		b = appendString(b, k)
		b = appendString(b, c.Labels[k])
	}
	return b, nil
}

// DecodeChangeset reads a changeset. It accepts only what Encode produces.
func DecodeChangeset(b []byte) (Changeset, error) {
	d := &decoder{b: b}
	d.version()
	var c Changeset
	for range d.count(idSize) {
		c.Parents = append(c.Parents, d.id())
		if d.err != nil {
			break
		}
	}
	c.Tree = d.id()
	for range d.count(2) {
		ch := Change{Mode: Mode(d.byte()), Path: d.string()}
		if ch.Mode == 0 {
			ch.Deleted = true
		} else {
			ch.ID = d.id()
		}
		c.Changes = append(c.Changes, ch)
		if d.err != nil {
			break
		}
	}
	c.Author = d.signature()
	c.Committer = d.signature()
	c.Message = d.string()
	last := ""
	for range d.count(2) {
		k, v := d.string(), d.string()
		if d.err != nil {
			break
		}
		if k <= last { // also rejects an empty key
			d.fail("label %q is empty, out of order or repeated", k)
			break
		}
		if c.Labels == nil {
			c.Labels = make(map[string]string)
		}
		c.Labels[k] = v
		last = k
	}
	d.end()
	if d.err != nil {
		return Changeset{}, d.err
	}
	if err := c.validate(); err != nil {
		return Changeset{}, err
	}
	return c, nil
}
