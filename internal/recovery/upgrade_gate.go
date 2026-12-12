package recovery

import (
	"context"
	"crypto/subtle"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"piped/internal/config"
	"piped/internal/lifecycle"
	"piped/internal/store"
)

// UpgradeGate has no filesystem or SQL work on the normal HTTP request path.
// Only a candidate waiting for the coordinated commit polls its private journal.
type UpgradeGate struct {
	pending atomic.Bool
	state   UpgradeStatus
	envFile string
}

// UpgradeStartup supplies the private write capability before migration and
// startup recovery. It never gives HTTP input a way to select that capability.
func UpgradeStartup(ctx context.Context, envFile, version string) (context.Context, *UpgradeGate, error) {
	gate := &UpgradeGate{envFile: envFile}
	state, err := loadUpgradeState(envFile)
	if errors.Is(err, os.ErrNotExist) {
		return ctx, gate, nil
	}
	if err != nil && !(errors.Is(err, errUpgradeConfiguration) && (state.Phase == "committed" || state.Phase == "rolled_back")) {
		return nil, nil, err
	}
	if state.Phase == "committed" || state.Phase == "rolled_back" {
		if err == nil {
			// Re-sync an interrupted decision before completing its SQL cleanup.
			expected := state.Target
			if state.Phase == "rolled_back" {
				expected = state.Source
			}
			if err := CommitUpgrade(ctx, envFile, expected); err != nil {
				return nil, nil, err
			}
		}
		return ctx, gate, nil
	}
	expected, expectedSchema := state.Target, state.TargetSchema
	if state.Phase == "restored" {
		expected, expectedSchema = state.Source, state.SourceSchema
	} else if state.Phase != "ready" {
		return nil, nil, errors.New("the updater must finish checkpoint recovery before starting Piped")
	}
	schema, err := store.SchemaFingerprint()
	if err != nil {
		return nil, nil, err
	}
	if version != expected || schema != expectedSchema {
		return nil, nil, errors.New("application identity does not match the pending update checkpoint")
	}
	ctx, err = store.WithUpdateMigrationAuthority(ctx, state.Authority)
	if err != nil {
		return nil, nil, err
	}
	gate.state = state.UpgradeStatus
	gate.pending.Store(true)
	return ctx, gate, nil
}

func loadUpgradeState(envFile string) (upgradeState, error) {
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		return upgradeState{}, err
	}
	defer clear(document)
	root, err := openUpgradeRoot(settings, false)
	if err != nil {
		return upgradeState{}, err
	}
	defer root.Close()
	return readUpgradeState(root, "current", settings, document)
}

// UpgradeProbe is used by the local healthcheck CLI and trusted updater. This
// permits a readiness check while ordinary client readiness remains closed.
func UpgradeProbe(envFile string) (string, error) {
	state, err := loadUpgradeState(envFile)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errUpgradeConfiguration) && (state.Phase == "committed" || state.Phase == "rolled_back") {
		return "", nil
	}
	if err != nil {
		settings, settingsErr := config.LoadSettings(envFile)
		if settingsErr == nil && settings.Vault == nil {
			return "", nil // Public readiness remains usable without the private key.
		}
		return "", err
	}
	if state.Phase == "ready" || state.Phase == "restored" {
		return state.ID, nil
	}
	return "", nil
}

func InspectUpgrade(envFile string) (UpgradeStatus, error) {
	state, err := loadUpgradeState(envFile)
	if errors.Is(err, os.ErrNotExist) {
		return UpgradeStatus{}, nil
	}
	return state.UpgradeStatus, err
}

func (gate *UpgradeGate) AllowRequest(method, path, probe string) bool {
	if !gate.pending.Load() {
		return true
	}
	if method != "GET" && method != "HEAD" {
		return false
	}
	if path == "/api/ready" {
		return subtle.ConstantTimeCompare([]byte(probe), []byte(gate.state.ID)) == 1
	}
	if path == "/api/health" || path == "/api/auth/me" || path == "/api/update" {
		return true
	}
	return !strings.HasPrefix(path, "/api/") && path != "/api" && path != "/mcp" && !strings.HasPrefix(path, "/mcp/")
}

// Wait does not open writes on a file rename alone: its directory sync may
// still be pending. The subsequent SQL guard release proves the marker's sync
// completed before clients can receive successful mutation acknowledgements.
func (gate *UpgradeGate) Wait(ctx context.Context, db *store.Store) error {
	if !gate.pending.Load() {
		return nil
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, err := loadUpgradeState(gate.envFile)
		if err != nil {
			return err
		}
		if state.ID != gate.state.ID || state.Source != gate.state.Source || state.Target != gate.state.Target {
			return errors.New("pending update checkpoint changed before commit")
		}
		completed := "committed"
		if gate.state.Phase == "restored" {
			completed = "rolled_back"
		}
		if state.Phase == completed {
			bounded, cancel := context.WithTimeout(ctx, lifecycle.StorageTimeout)
			active, err := db.UpdateGuardActive(bounded)
			cancel()
			if err != nil {
				return err
			}
			if !active {
				gate.pending.Store(false)
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
