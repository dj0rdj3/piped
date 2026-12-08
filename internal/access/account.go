package access

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
)

// Account is private authentication material. Public users and actors never
// contain a password hash, and accidental transport serialization fails closed.
type Account struct {
	User
	PasswordHash string
}

func (Account) MarshalJSON() ([]byte, error) {
	return nil, errors.New("authentication records are private")
}

// Authenticated retains a one-way version of the verified password record so
// SQL can reject stale callers without carrying its Argon2id hash through services.
func Authenticated(account Account, identity Identity) Actor {
	return Actor{User: account.User, Identity: identity, passwordVersion: sha256.Sum256([]byte(account.PasswordHash))}
}

func (actor Actor) MatchesPasswordVersion(hash string) bool {
	current := sha256.Sum256([]byte(hash))
	return subtle.ConstantTimeCompare(current[:], actor.passwordVersion[:]) == 1
}
