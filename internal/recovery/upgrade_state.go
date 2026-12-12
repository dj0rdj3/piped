package recovery

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"piped/internal/config"
)

var errUpgradeConfiguration = errors.New("update checkpoint configuration has changed")

// UpgradeStatus contains no backup key, database address or write capability.
// Its commit decision is durable before a candidate can acknowledge mutations.
type UpgradeStatus struct {
	ID           string `json:"id"`
	Phase        string `json:"phase"`
	Source       string `json:"source"`
	Target       string `json:"target"`
	SourceSchema string `json:"source_schema"`
	TargetSchema string `json:"target_schema"`
}

type upgradeState struct {
	UpgradeStatus
	Format        int    `json:"format"`
	Binding       string `json:"configuration_binding"`
	Authority     string `json:"authority"`
	Passphrase    string `json:"passphrase"`
	ArchiveSHA256 string `json:"archive_sha256"`
}

func upgradeDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func upgradeRandom() string {
	var value [32]byte
	_, _ = rand.Read(value[:])
	return hex.EncodeToString(value[:])
}

func upgradeHex(value string) bool {
	decoded, err := hex.DecodeString(value)
	defer clear(decoded)
	return err == nil && len(decoded) == 32 && value == strings.ToLower(value)
}

func (state upgradeState) validate(document []byte) error {
	if state.Format != 1 || !upgradeHex(state.ID) || !upgradeHex(state.Authority) || !upgradeHex(state.Passphrase) || !upgradeHex(state.SourceSchema) || !upgradeHex(state.TargetSchema) || !upgradeHex(state.Binding) {
		return errors.New("update checkpoint does not match this installation's configuration and key")
	}
	if state.Source == state.Target || len(state.Source) > 128 || len(state.Target) > 128 || !strings.HasPrefix(state.Source, "v") || !strings.HasPrefix(state.Target, "v") || strings.ContainsAny(state.Source+state.Target, "\x00\r\n\t ") {
		return errors.New("invalid update checkpoint release identity")
	}
	switch state.Phase {
	case "creating", "ready", "rollback_pending", "restoring", "restored", "committed", "rolled_back":
	default:
		return errors.New("invalid update checkpoint phase")
	}
	if state.ArchiveSHA256 != "" && !upgradeHex(state.ArchiveSHA256) || state.ArchiveSHA256 == "" && state.Phase != "creating" && state.Phase != "rolled_back" {
		return errors.New("update checkpoint has no verified archive")
	}
	if state.Binding != upgradeDigest(document) {
		return errUpgradeConfiguration
	}
	return nil
}

func openUpgradeRoot(settings *config.Configuration, create bool) (*os.Root, error) {
	parent, err := os.OpenRoot(settings.DataDirectory)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	if create {
		if err := parent.Mkdir(upgradeDirectory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := parent.Lstat(upgradeDirectory)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("update checkpoint directory must be private (0700) and cannot be a link")
	}
	root, err := parent.OpenRoot(upgradeDirectory)
	if err != nil {
		return nil, err
	}
	directory, err := root.Open(".")
	if err != nil {
		_ = root.Close() // Read-only descriptor cleanup cannot replace the validation error.
		return nil, err
	}
	opened, statErr := directory.Stat()
	if err := errors.Join(statErr, directory.Close()); err != nil {
		_ = root.Close() // No buffered writes belong to the directory descriptor.
		return nil, err
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		_ = root.Close() // Preserve the identity-validation failure.
		return nil, errors.New("update checkpoint directory changed while opening")
	}
	if create {
		file, err := parent.Open(".")
		if err != nil {
			_ = root.Close() // Preserve the failed parent-directory open.
			return nil, err
		}
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			_ = root.Close() // Preserve the publication durability failure.
			return nil, err
		}
	}
	return root, nil
}

func readUpgradeState(root *os.Root, name string, settings *config.Configuration, document []byte) (upgradeState, error) {
	var state upgradeState
	info, err := root.Lstat(name)
	if err != nil {
		return state, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 64*1024 {
		return state, errors.New("update checkpoint state must be a bounded private regular file")
	}
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return state, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return state, err
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm()&0077 != 0 {
		return state, errors.New("update checkpoint state changed while opening")
	}
	sealed, err := io.ReadAll(io.LimitReader(file, 64*1024+1))
	if err != nil {
		return state, err
	}
	plain, err := settings.Vault.Open("recovery:upgrade-state", sealed)
	if err != nil {
		return state, err
	}
	defer clear(plain)
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return state, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return state, errors.New("invalid update checkpoint state contents")
	}
	return state, state.validate(document)
}

func writeUpgradeState(root *os.Root, name string, settings *config.Configuration, document []byte, state upgradeState) error {
	if err := state.validate(document); err != nil {
		return err
	}
	plain, _ := json.Marshal(state)
	defer clear(plain)
	sealed := settings.Vault.Seal("recovery:upgrade-state", plain)
	temporary := ".state-" + upgradeRandom()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	_, writeErr := file.Write(sealed)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := root.Rename(temporary, name); err != nil {
		return err
	}
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

// The operation lock excludes active exporters/restorers. A killed operation's
// plaintext spool is expendable: recovery always re-authenticates its retained
// encrypted archive. Never collect archive files or unknown operator files here.
func cleanupUpgradeStages(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	changed := false
	for {
		entries, err := directory.ReadDir(64)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if suffix, ok := strings.CutPrefix(name, ".state-"); ok && upgradeHex(suffix) {
				if err := root.Remove(name); err != nil {
					return err
				}
				changed = true
				continue
			}
			for _, prefix := range []string{".backup-stage-", ".restore-stage-"} {
				suffix, ok := strings.CutPrefix(name, prefix)
				if !ok || len(suffix) > 10 || suffix == "" || strings.ContainsAny(suffix, "+-") {
					continue
				}
				if _, err := strconv.ParseUint(suffix, 10, 32); err != nil {
					continue
				}
				if err := root.RemoveAll(name); err != nil {
					return err
				}
				changed = true
			}
		}
		if errors.Is(err, io.EOF) {
			if changed {
				return directory.Sync()
			}
			return nil
		}
	}
}
