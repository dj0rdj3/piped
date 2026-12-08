package auth

import (
	"context"

	"piped/internal/access"
)

// User mutations share validation and hashing across browser and MCP handlers.
// The store rechecks the actor inside the transaction that changes the account.
func (s *Service) CreateUser(ctx context.Context, actor access.Actor, username, password string) (access.User, error) {
	name, err := NormalizeUsername(username)
	if err != nil {
		return access.User{}, err
	}
	hash, err := s.Hasher.Hash(password)
	if err != nil {
		return access.User{}, err
	}
	account, err := s.Store.CreateUser(ctx, actor, name, hash)
	return account.User, err
}

func (s *Service) ChangePassword(ctx context.Context, actor access.Actor, id int64, password string) error {
	hash, err := s.Hasher.Hash(password)
	if err != nil {
		return err
	}
	return s.Store.ChangePassword(ctx, actor, id, hash)
}
