package jobs

import (
	"context"
	"piped/internal/access"
	jobmodel "piped/internal/jobs/model"
	"piped/internal/pagination"
	"piped/internal/secrets"
)

// Repository owns complete atomic persistence operations for this feature.
type Repository interface {
	JobsPage(context.Context, access.Actor, pagination.ListRequest) (pagination.Page[jobmodel.Job], error)
	VerifyVault(context.Context, *secrets.Vault) error
	Authorize(context.Context, access.Actor, string) error
	SaveJob(context.Context, access.Actor, jobmodel.Job, []jobmodel.JobSecret, bool) (jobmodel.Job, error)
	CopyJob(context.Context, access.Actor, jobmodel.Job, []jobmodel.JobSecret, jobmodel.JobCopy, func([]jobmodel.JobSecret) ([]jobmodel.JobSecret, error)) (jobmodel.Job, error)
	Jobs(context.Context, access.Actor) ([]jobmodel.Job, error)
	DeleteJob(context.Context, access.Actor, string, int64) error
}
