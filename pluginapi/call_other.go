//go:build !wasip1 || !wasm

package pluginapi

import "errors"

func fileIO(_, _ uint32, _ []byte) int32 { return -1 }

func Call(_ string, _, _ any) error {
	return errors.New("plugin host calls require Piped's WASI runtime")
}
