//go:build development

package execution

import (
	"context"
	"piped/internal/access"
)

type fixtureCleanup interface {
	DeleteCompletedRun(context.Context, access.Actor, string) error
}

// DeleteCompletedFixture is internal development tooling. The production engine
// interface never references cleanup, so its SQL implementation remains unlinked.
func (e *Engine) DeleteCompletedFixture(ctx context.Context, actor access.Actor, id string) error {
	if e == nil {
		return ErrInactive
	}
	cleanup, ok := e.db.(fixtureCleanup)
	if !ok {
		return ErrInactive
	}
	return cleanup.DeleteCompletedRun(ctx, actor, id)
}
