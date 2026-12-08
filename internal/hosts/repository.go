package hosts

import (
	"context"
	"piped/internal/access"
	hostmodel "piped/internal/hosts/model"
	"piped/internal/pagination"
	"piped/internal/secrets"
)

// Repository owns complete atomic persistence operations for this feature.
type Repository interface {
	HostsPage(context.Context, access.Actor, pagination.ListRequest) (pagination.Page[hostmodel.Host], error)
	VerifyVault(context.Context, *secrets.Vault) error
	SaveHost(context.Context, access.Actor, hostmodel.Host, []byte, []byte, bool) (hostmodel.Host, error)
	Hosts(context.Context, access.Actor) ([]hostmodel.Host, error)
	DeleteHost(context.Context, access.Actor, string, int64) error
}
