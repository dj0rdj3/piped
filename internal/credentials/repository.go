package credentials

import (
	"context"
	"piped/internal/access"
	credentialmodel "piped/internal/credentials/model"
	"piped/internal/pagination"
	"piped/internal/secrets"
)

// Repository owns complete atomic persistence operations for this feature.
type Repository interface {
	CredentialsPage(context.Context, access.Actor, pagination.ListRequest) (pagination.Page[credentialmodel.Credential], error)
	VerifyVault(context.Context, *secrets.Vault) error
	CreateCredential(context.Context, access.Actor, credentialmodel.Credential, []byte) (credentialmodel.Credential, error)
	Credentials(context.Context, access.Actor) ([]credentialmodel.Credential, error)
	RenameCredential(context.Context, access.Actor, string, string) error
	DeleteCredential(context.Context, access.Actor, string) error
}
