package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"piped/internal/recovery"
	"piped/internal/update"
)

// This maintenance mode is called by the trusted supervisor or a temporary
// isolated container. It has no HTTP endpoint and accepts no secret arguments.
func runUpdateCheckpoint(options cliOptions, output io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if options.checkpointAction != "prepare" && (options.checkpointVersion != "" || options.checkpointSchema != "") {
		return errors.New("candidate metadata is accepted only when preparing a checkpoint")
	}
	switch options.checkpointAction {
	case "preflight":
		return recovery.PreflightUpgradeSpace(ctx, options.envFile)
	case "prepare":
		return recovery.PrepareUpgrade(ctx, options.envFile, update.Version, options.checkpointVersion, options.checkpointSchema)
	case "restore":
		return recovery.RollbackUpgrade(ctx, options.envFile)
	case "rollback-intent":
		return recovery.BeginUpgradeRollback(ctx, options.envFile)
	case "commit":
		return recovery.CommitUpgrade(ctx, options.envFile, update.Version)
	case "status":
		status, err := recovery.InspectUpgrade(options.envFile)
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(status)
	default:
		return errors.New("checkpoint action must be preflight, prepare, rollback-intent, restore, commit, or status")
	}
}
