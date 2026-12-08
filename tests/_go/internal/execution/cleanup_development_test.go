//go:build development

package execution

import (
	"context"
	"errors"
	"piped/internal/access"
	"testing"
)

type withoutFixtureCleanup struct{ Repository }

func TestDevelopmentCleanupRequiresItsOwnRepositoryCapability(t *testing.T) {
	var absent *Engine
	for _, engine := range []*Engine{absent, {db: withoutFixtureCleanup{}}} {
		if err := engine.DeleteCompletedFixture(context.Background(), access.Actor{}, "fixture"); !errors.Is(err, ErrInactive) {
			t.Fatal("unavailable fixture cleanup accepted", err)
		}
	}
}
