//go:build !wasip1 || !wasm

package pluginapi

import "errors"

func Call(_ string, _, _ any) error {
	return errors.New("plugin host calls require Piped's WASI runtime")
}
