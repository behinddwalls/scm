package worktree

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/behinddwalls/scm/platform/base/object"
)

const (
	checkoutFile   = metaDir + "/checkout.json"
	checkoutFormat = 1
)

// ErrNotFound means that a folder is not inside a checkout.
var ErrNotFound = errors.New("not inside a checkout")

// Source says where a checkout's files come from.
type Source struct {
	Server string `json:"server"`
	Repo   string `json:"repo"`
	// Ref is the line of history that the checkout follows.
	Ref string `json:"ref"`
	// Scope says which part of the repository the checkout holds.
	Scope Scope `json:"scope,omitempty"`
}

// Checkout is what a checkout knows about itself, apart from its files. It is
// small, so commands that need nothing else stay fast in any repository.
type Checkout struct {
	Source
	// Dir is the checkout's top folder.
	Dir string `json:"-"`
	// Base is the changeset that local changes are relative to. It is zero in
	// a repository that has none yet.
	Base object.ID `json:"base"`
	// Unlanded is nil if Base came from the server's ref.
	Unlanded *Unlanded `json:"unlanded,omitempty"`
	// SyncingTo is the changeset that the files are being moved to. If it is
	// set when the checkout is opened, that was interrupted, and the files are
	// partly of one changeset and partly of the other.
	SyncingTo object.ID `json:"syncingTo,omitzero"`
	// Combined says what each file becomes that changed on both sides of a sync.
	// It is saved before the files change, so after an interruption it tells
	// which of them are done. The next commit clears it.
	Combined map[string]Combined `json:"combined,omitempty"`
}

// Combined is a file with the changes of both sides.
type Combined struct {
	File
	// Conflict means that it has both versions of some lines, for the user to
	// choose from.
	Conflict bool `json:"conflict,omitempty"`
}

// Unlanded describes the changesets that were committed here and have not
// landed yet. The newest is the checkout's base.
type Unlanded struct {
	// From is the base that the first of them was made on.
	From object.ID `json:"from"`
	// Changesets are in the order they were made.
	Changesets []object.ID `json:"changesets"`
	// RequestID goes along with every try to land them, so that they land only
	// once even if a reply is lost.
	RequestID string `json:"requestId"`
}

// NewRepo reports whether the first of them starts the repository.
func (u *Unlanded) NewRepo() bool { return u.From.IsZero() }

// Find returns the checkout that dir is in. It works while another command is
// changing the checkout.
func Find(dir string) (Checkout, error) {
	start, err := filepath.Abs(dir)
	if err != nil {
		return Checkout{}, err
	}
	if _, err := os.Stat(start); err != nil {
		return Checkout{}, err
	}
	for d := start; ; d = filepath.Dir(d) {
		info, err := os.Lstat(filepath.Join(d, metaDir))
		if err == nil && info.IsDir() {
			return readCheckout(d)
		}
		if d == filepath.Dir(d) {
			return Checkout{}, fmt.Errorf("%s is %w", start, ErrNotFound)
		}
	}
}

type checkoutJSON struct {
	Format int `json:"format"`
	Checkout
}

func readCheckout(dir string) (Checkout, error) {
	name := filepath.Join(dir, checkoutFile)
	b, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return Checkout{}, fmt.Errorf("the checkout in %s was never finished: delete the folder and check out again", dir)
	}
	if err != nil {
		return Checkout{}, err
	}
	var c checkoutJSON
	if err := json.Unmarshal(b, &c); err != nil {
		return Checkout{}, fmt.Errorf("read %s: %w", name, err)
	}
	if c.Format != checkoutFormat {
		return Checkout{}, errOtherVersion(dir)
	}
	c.Dir = dir
	return c.Checkout, nil
}

func errOtherVersion(dir string) error {
	return fmt.Errorf("the checkout in %s was made by another version of scm", dir)
}

// Rel turns the name of a file on disk into its path in the repository. The
// file need not exist.
func (c Checkout) Rel(name string) (string, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(c.Dir, abs)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is outside the checkout in %s", name, c.Dir)
	}
	return filepath.ToSlash(rel), nil
}
