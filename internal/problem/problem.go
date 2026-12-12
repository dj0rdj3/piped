// Package problem defines application failures independently of any transport.
package problem

import (
	"errors"
	"regexp"
)

var diagnosticPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type Kind string

const (
	Invalid      Kind = "invalid"
	Unauthorized Kind = "unauthorized"
	Forbidden    Kind = "forbidden"
	Missing      Kind = "missing"
	Conflict     Kind = "conflict"
	Unavailable  Kind = "unavailable"
	Uncertain    Kind = "uncertain_commit"
)

type Error struct {
	kind    Kind
	message string
	code    string
}

func New(kind Kind, message string) *Error { return &Error{kind: kind, message: message} }
func (e *Error) Error() string             { return e.message }
func (e *Error) Kind() Kind                { return e.kind }
func (e *Error) Code() string              { return e.code }

// NewCoded adds a host-owned diagnostic identifier. Never pass guest output,
// transport errors, addresses or configuration values as a code.
func NewCoded(kind Kind, code, message string) *Error {
	if !diagnosticPattern.MatchString(code) {
		code = ""
	}
	return &Error{kind: kind, code: code, message: message}
}

type Failure interface {
	error
	Kind() Kind
}

func As(err error) (Failure, bool) {
	var failure Failure
	ok := errors.As(err, &failure)
	return failure, ok
}
