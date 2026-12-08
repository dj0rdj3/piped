// Package testidentity resolves private account fixtures without copying hashes
// into public callers. It is never linked into application artifacts.
package testidentity

import (
	"context"
	"piped/internal/access"
	"testing"
	"time"
)

type accounts interface {
	UserByName(context.Context, string) (access.Account, error)
}

func Account(t testing.TB, db accounts, user access.User) access.Account {
	t.Helper()
	account, err := db.UserByName(context.Background(), user.Username)
	if err != nil {
		t.Fatal("resolve private fixture account", err)
	}
	return account
}

type sessions interface {
	accounts
	CreateSession(context.Context, access.Account, string, int64, int64) error
}

func Session(t testing.TB, db sessions, user access.User, hash string) access.Actor {
	t.Helper()
	account := Account(t, db, user)
	if err := db.CreateSession(context.Background(), account, hash, time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal("create isolated fixture session", err)
	}
	return access.Authenticated(account, access.SessionIdentity{Hash: hash})
}
