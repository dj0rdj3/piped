package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

func TestServerReclamationCancelledDuringSessionIdentificationDoesNotBeginMaintenance(t *testing.T) {
	for _, dialect := range []string{"postgres", "mariadb"} {
		t.Run(dialect, func(t *testing.T) {
			interrupt, cancel := context.WithCancel(context.Background())
			defer cancel()
			identified := false
			fixture := &protocolFixture{response: func(query string) []driver.Value {
				switch query {
				case "SELECT pg_backend_pid()", "SELECT CONNECTION_ID()":
					identified = true
					cancel()
					return []driver.Value{int64(7)}
				default:
					t.Errorf("cancelled reclamation dispatched a data query: %s", query)
					return nil
				}
			}}
			db := protocolStore(t, dialect, fixture)
			err := db.ReclaimServerOutput(context.Background(), interrupt)
			if !identified || !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation during identification was skipped or lost", identified, err)
			}
			for _, query := range fixture.calls {
				if strings.HasPrefix(query, "SET ") || strings.HasPrefix(query, "VACUUM ") || strings.HasPrefix(query, "ALTER TABLE ") {
					t.Errorf("cancelled reclamation began maintenance: %s", query)
				}
			}
		})
	}
}
