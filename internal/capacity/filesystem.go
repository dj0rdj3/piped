package capacity

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func availableMiB(path string) (uint64, error) {
	for {
		var status unix.Statfs_t
		if err := unix.Statfs(path, &status); err != nil {
			parent := filepath.Dir(path)
			if errors.Is(err, os.ErrNotExist) && parent != path {
				path = parent
				continue
			}
			return 0, ErrLimited
		}
		return availableFromStat(status)
	}
}

func availableFromStat(status unix.Statfs_t) (uint64, error) {
	if status.Bsize <= 0 || status.Files > 0 && status.Ffree == 0 {
		return 0, ErrLimited
	}
	size := uint64(status.Bsize)
	if status.Bavail > math.MaxUint64/size {
		return math.MaxUint64 >> 20, nil
	}
	return status.Bavail * size >> 20, nil
}

// RequireSpace is for bounded offline/staging writes. Runtime admission uses the
// constant-time cached check; staging also checks its actual destination volume.
// Other processes can consume disk concurrently, so write errors still abort and
// preserve the running installation or the authenticated recovery source.
func RequireSpace(ctx context.Context, path string, additionalBytes uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	state := Snapshot(ctx)
	return RequireSpaceWithReserve(ctx, path, additionalBytes, state.MinimumMiB)
}

// RequireSpaceWithReserve checks an offline/preflight destination directly. It
// must not replace cached admission checks on runtime or HTTP paths.
func RequireSpaceWithReserve(ctx context.Context, path string, additionalBytes uint64, minimumMiB uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if minimumMiB == 0 {
		return nil
	}
	available, err := availableMiB(path)
	if err != nil {
		return err
	}
	additionalMiB := additionalBytes >> 20
	if additionalBytes&((1<<20)-1) != 0 {
		additionalMiB++
	}
	if available < uint64(minimumMiB)+additionalMiB {
		return ErrLimited
	}
	return nil
}
