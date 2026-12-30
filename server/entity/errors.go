package entity

import (
	"errors"
	"fmt"
)

var (
	// ErrInvalid means that the request can never succeed as it stands.
	ErrInvalid = errors.New("invalid request")
	// ErrNotFound means that something the request names does not exist.
	ErrNotFound = errors.New("not found")
	// ErrAlreadyExists means that a ref to be created is already there.
	ErrAlreadyExists = errors.New("already exists")
	// ErrContention means that others kept moving the ref first. Trying again
	// is safe.
	ErrContention = errors.New("too many changes to the ref at once")
	// ErrUnknownFormat means that a newer server has written to the repository
	// in a way that this one does not know. Only upgrading this one helps.
	ErrUnknownFormat = errors.New("written by a newer server")
	// ErrBehind means that a ref's log has moves that the database lacks. The
	// ref can't move until someone calls Recover.
	ErrBehind = errors.New("the database is older than the ref's log, and Recover can repair it")
	// ErrDamaged means that stored data is not what was written, or that
	// something stored refers to an object that is not there. Trying again does
	// not help. Someone has to look at the storage.
	ErrDamaged = errors.New("damaged data in storage")
)

// IsRequestError reports whether an error of a controller is about the request
// itself: ErrInvalid, ErrNotFound or ErrAlreadyExists. The text of such an error
// never includes what a store said, so it is fit for a client. Any other error can
// hold addresses and keys from storage.
func IsRequestError(err error) bool {
	return errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrAlreadyExists)
}

// Invalidf returns an ErrInvalid that says what is wrong with the request.
func Invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)
}

// Invalid marks an error from checking a request as ErrInvalid. It keeps the
// text, because that says what is invalid. Never give it an error from a store.
func Invalid(err error) error { return invalidError{err} }

type invalidError struct{ error }

func (e invalidError) Unwrap() []error { return []error{ErrInvalid, e.error} }

// Damagedf returns an ErrDamaged. It wraps no other error, so that a bad ID in
// storage, for example, is not taken for one in the request.
func Damagedf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDamaged, fmt.Sprintf(format, args...))
}
