package entity

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestValidateRepoName(t *testing.T) {
	for name, ok := range map[string]bool{
		"a": true, "a-b_c.d": true, "0": true, strings.Repeat("a", 100): true,
		"": false, ".a": false, "-a": false, "A": false, "a/b": false, "a b": false, "é": false, strings.Repeat("a", 101): false,
	} {
		if err := ValidateRepoName(name); (err == nil) != ok {
			t.Errorf("ValidateRepoName(%q) returned %v", name, err)
		}
	}
}

// TestIsRequestError lists every kind of error, because the text of a request error
// goes to clients.
func TestIsRequestError(t *testing.T) {
	for err, want := range map[error]bool{
		ErrInvalid: true, ErrNotFound: true, ErrAlreadyExists: true,
		ErrContention: false, ErrUnknownFormat: false, ErrBehind: false, ErrDamaged: false,
		errors.New("dial 10.0.0.1: refused"): false,
	} {
		if got := IsRequestError(fmt.Errorf("repository demo: %w", err)); got != want {
			t.Errorf("IsRequestError is %v for %v", got, err)
		}
	}
}
