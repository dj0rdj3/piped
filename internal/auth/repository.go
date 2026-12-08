package auth

import (
	"context"
	"piped/internal/access"
	"piped/internal/pagination"
)

// Repository owns account/session/key operations, including their atomic fresh
// authority checks. Other features provide their own read and mutation ports.
type Repository interface {
	Users(context.Context, access.Actor) ([]access.User, error)
	HasUsers(context.Context) (bool, error)
	ReauthenticationHash(context.Context, access.Actor) (string, error)
	UserByName(context.Context, string) (access.Account, error)
	InitAdmin(context.Context, string, string) (access.Account, error)
	CreateSession(context.Context, access.Account, string, int64, int64) error
	Session(context.Context, string, int64) (access.Actor, error)
	DeleteSession(context.Context, string) error
	CreateUser(context.Context, access.Actor, string, string) (access.Account, error)
	ChangePassword(context.Context, access.Actor, int64, string) error
	ResolveAPIKey(context.Context, string, int64) (access.Actor, error)
	CreateUserAPIKey(context.Context, access.Actor, access.APIKey, string) error
	RevokeUserAPIKey(context.Context, access.Actor, string) error
	Authorize(context.Context, access.Actor, string) error
	UsersPage(context.Context, access.Actor, pagination.ListRequest) (pagination.Page[access.User], error)
	APIKeysPage(context.Context, access.Actor, pagination.ListRequest) (pagination.Page[access.APIKey], error)
	SaveUserSettings(context.Context, access.Actor, access.UserSettings) error
	DeleteUser(context.Context, access.Actor, int64) error
}
