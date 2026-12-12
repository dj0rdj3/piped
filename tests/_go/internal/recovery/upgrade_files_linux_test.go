//go:build linux

package recovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"piped/internal/store"
	"piped/tests/testsyscall"
)

func TestUpgradeFileAndJournalFailuresRetainRecoverableState(t *testing.T) {
	// Readback failures never change their archive. Authenticate one fixture up
	// front, then check its exact bytes and digest in each disposable process.
	// Sealing failures still decrypt every successful retry independently.
	settings, document, root, state := upgradeStateFixture(t)
	state.Passphrase = strings.Repeat("1", 64)
	payload := []byte("synthetic compressed database member")
	version := store.DatabaseVersion{Format: 2, Driver: "sqlite", Schema: state.SourceSchema}
	if err := sealUpgradeBackup(context.Background(), root, settings, document, state, version, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyUpgradeBackup(context.Background(), root, state); err != nil {
		t.Fatal("readback fixture is not authenticated", err)
	}
	ciphertext, err := root.ReadFile(state.ID + ".piped-backup")
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(t.TempDir(), "readback.piped-backup")
	if err := os.WriteFile(fixture, ciphertext, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPED_UPGRADE_READBACK_FIXTURE", fixture)
	// Discover syscall occurrences from successful controls, then fail each one.
	// Expectations describe durable files and retry outcomes, not implementation
	// branches or a replica of the reconciliation algorithm.
	for _, operation := range []string{"read-state", "write-state", "open-root", "create-root", "lock", "cleanup", "prune", "files", "single-file", "official-files", "seal-backup", "verify-backup"} {
		for _, boundary := range []string{"open", "stat", "lstat", "read", "write", "seek", "sync", "close", "mkdir", "rename", "remove", "readdir", "chmod", "file-chmod", "flock"} {
			t.Run(operation+"/"+boundary, func(t *testing.T) {
				report := filepath.Join(t.TempDir(), "boundaries")
				t.Setenv("PIPED_UPGRADE_FAULT_REPORT", report)
				t.Setenv("PIPED_UPGRADE_FAULT_AT", "0")
				testsyscall.Run(t, "TestUpgradeFileKernelFaultHelper", operation+":"+boundary)
				data, err := os.ReadFile(report)
				if err != nil {
					t.Fatal(err)
				}
				count, err := strconv.Atoi(string(data))
				if err != nil {
					t.Fatal(err)
				}
				for at := 1; at <= count; at++ {
					t.Run(strconv.Itoa(at), func(t *testing.T) {
						t.Setenv("PIPED_UPGRADE_FAULT_AT", strconv.Itoa(at))
						testsyscall.Run(t, "TestUpgradeFileKernelFaultHelper", operation+":"+boundary)
					})
				}
			})
		}
	}
}

func TestUpgradeFileKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	operation, boundary, ok := strings.Cut(scenario, ":")
	if !ok {
		return
	}
	numbers := map[string]uintptr{
		"open": unix.SYS_OPENAT, "stat": unix.SYS_FSTAT,
		"lstat": unix.SYS_NEWFSTATAT, "read": unix.SYS_READ,
		"write": unix.SYS_WRITE, "seek": unix.SYS_LSEEK,
		"sync": unix.SYS_FSYNC, "close": unix.SYS_CLOSE,
		"mkdir": unix.SYS_MKDIRAT, "rename": unix.SYS_RENAMEAT,
		"remove": unix.SYS_UNLINKAT, "readdir": unix.SYS_GETDENTS64,
		"chmod":      unix.SYS_FCHMODAT,
		"file-chmod": unix.SYS_FCHMOD,
		"flock":      unix.SYS_FLOCK,
	}
	number, ok := numbers[boundary]
	if !ok {
		t.Fatal("unknown upgrade filesystem boundary")
	}
	at, err := strconv.Atoi(os.Getenv("PIPED_UPGRADE_FAULT_AT"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var action func() error
	var verify func(error)
	switch operation {
	case "seal-backup", "verify-backup":
		settings, document, root, state := upgradeStateFixture(t)
		payload := []byte("synthetic compressed database member")
		version := store.DatabaseVersion{Format: 2, Driver: "sqlite", Schema: state.SourceSchema}
		seal := func() error {
			return sealUpgradeBackup(ctx, root, settings, document, state, version, bytes.NewReader(payload), int64(len(payload)))
		}
		var digest string
		var original []byte
		if operation == "verify-backup" {
			state.Passphrase = strings.Repeat("1", 64)
			original, err = os.ReadFile(os.Getenv("PIPED_UPGRADE_READBACK_FIXTURE"))
			if err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile(state.ID+".piped-backup", original, 0600); err != nil {
				t.Fatal(err)
			}
		}
		action = func() error {
			if operation == "seal-backup" {
				return seal()
			}
			var err error
			digest, err = verifyUpgradeBackup(ctx, root, state)
			return err
		}
		verify = func(operationErr error) {
			if operation == "seal-backup" && operationErr != nil {
				if err := root.Remove(state.ID + ".piped-backup"); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				if err := seal(); err != nil {
					t.Fatal("failed sealing could not be retried", err)
				}
			}
			if operation == "verify-backup" {
				if operationErr != nil {
					var err error
					digest, err = verifyUpgradeBackup(ctx, root, state)
					if err != nil {
						t.Fatal("failed archive readback could not be retried", err)
					}
				}
				actual, err := root.ReadFile(state.ID + ".piped-backup")
				if err != nil || !bytes.Equal(actual, original) || digest != fmt.Sprintf("%x", sha256.Sum256(original)) {
					t.Fatal("readback changed its authenticated source or acknowledged a partial fingerprint", err)
				}
				return
			}
			file, err := root.Open(state.ID + ".piped-backup")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			stage := t.TempDir()
			passphrase := []byte(state.Passphrase)
			defer clear(passphrase)
			if err := decryptArchive(ctx, file, stage, passphrase); err != nil {
				t.Fatal("completed or retried sealing lost authenticated archive contents", err)
			}
			for name, expected := range map[string][]byte{"database.jsonl.gz": payload, "configuration.env": document} {
				actual, err := os.ReadFile(filepath.Join(stage, name))
				if err != nil || !bytes.Equal(actual, expected) {
					t.Fatal("archive I/O failure changed an authenticated member", name, err)
				}
			}
		}
	case "official-files":
		stage, destination := t.TempDir(), t.TempDir()
		if err := os.Mkdir(filepath.Join(stage, "official"), 0700); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{".piped-plugins-source.json": "original plugin identity", ".piped-plugins-same.json": "unchanged identity"} {
			if err := os.WriteFile(filepath.Join(stage, "official", name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(destination, name), []byte("candidate identity"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		for name, value := range map[string]string{".piped-plugins-candidate.json": "obsolete candidate identity", "operator-note": "unrelated bytes"} {
			if err := os.WriteFile(filepath.Join(destination, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		action = func() error { return restoreUpgradeOfficialFiles(ctx, stage, destination) }
		verify = func(operationErr error) {
			if operationErr != nil {
				if err := action(); err != nil {
					t.Fatal("interrupted plugin identity restoration could not be retried", err)
				}
			}
			for name, expected := range map[string]string{".piped-plugins-source.json": "original plugin identity", ".piped-plugins-same.json": "unchanged identity", "operator-note": "unrelated bytes"} {
				actual, err := os.ReadFile(filepath.Join(destination, name))
				if err != nil || string(actual) != expected {
					t.Fatal("plugin identity restoration lost source or operator state", name, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(destination, ".piped-plugins-candidate.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("completed plugin identity restoration retained candidate metadata", err)
			}
		}
	case "open-root", "create-root", "lock", "cleanup", "prune":
		settings, document, root, current := upgradeStateFixture(t)
		if operation == "create-root" {
			if err := root.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(settings.DataDirectory, upgradeDirectory)); err != nil {
				t.Fatal(err)
			}
		}
		var release func()
		var obsolete []string
		if operation == "cleanup" || operation == "prune" {
			current.Phase, current.ArchiveSHA256 = "ready", strings.Repeat("3", 64)
			if err := writeUpgradeState(root, "current", settings, document, current); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string]string{current.ID + ".piped-backup": "current archive", "operator-note": "operator-owned bytes"} {
				if err := root.WriteFile(name, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if operation == "cleanup" {
				obsolete = []string{".state-" + strings.Repeat("2", 64), ".backup-stage-123", ".restore-stage-456"}
				if err := root.WriteFile(obsolete[0], []byte("abandoned encrypted state"), 0600); err != nil {
					t.Fatal(err)
				}
				for _, name := range obsolete[1:] {
					if err := root.Mkdir(name, 0700); err != nil {
						t.Fatal(err)
					}
					if err := root.WriteFile(name+"/plaintext-spool", []byte("expendable staged data"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				previous := current
				previous.ID, previous.Phase = strings.Repeat("4", 64), "committed"
				if err := writeUpgradeState(root, "previous", settings, document, previous); err != nil {
					t.Fatal(err)
				}
				if err := root.WriteFile(previous.ID+".piped-backup", []byte("previous archive"), 0600); err != nil {
					t.Fatal(err)
				}
				obsolete = []string{strings.Repeat("5", 64) + ".piped-backup", strings.Repeat("6", 64) + ".piped-backup"}
				for _, name := range obsolete {
					if err := root.WriteFile(name, []byte("obsolete archive"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		action = func() error {
			switch operation {
			case "open-root", "create-root":
				opened, err := openUpgradeRoot(settings, operation == "create-root")
				if err != nil {
					return err
				}
				return opened.Close()
			case "lock":
				var err error
				release, err = lockUpgrade(root)
				return err
			case "cleanup":
				return cleanupUpgradeStages(root)
			default:
				return pruneUpgradeBackups(root, settings, document, current)
			}
		}
		verify = func(error) {
			if release != nil {
				release()
			}
			if operation == "open-root" || operation == "create-root" {
				opened, err := openUpgradeRoot(settings, true)
				if err != nil {
					t.Fatal("checkpoint root could not be reopened after transient failure", err)
				}
				defer opened.Close()
				info, err := os.Lstat(filepath.Join(settings.DataDirectory, upgradeDirectory))
				if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
					t.Fatal("checkpoint root lost its private directory protection", err)
				}
				return
			}
			if err := action(); err != nil {
				t.Fatal("checkpoint filesystem operation could not be retried", operation, err)
			}
			if operation == "lock" {
				release()
				return
			}
			for _, name := range obsolete {
				if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("successful cleanup retained an obsolete operation file", name, err)
				}
			}
			for name, expected := range map[string]string{current.ID + ".piped-backup": "current archive", "operator-note": "operator-owned bytes"} {
				data, err := root.ReadFile(name)
				if err != nil || string(data) != expected {
					t.Fatal("cleanup damaged a retained archive or unrelated file", name, err)
				}
			}
			if operation == "prune" {
				data, err := root.ReadFile(strings.Repeat("4", 64) + ".piped-backup")
				if err != nil || string(data) != "previous archive" {
					t.Fatal("cleanup discarded the previous verified checkpoint", err)
				}
			}
		}
	case "read-state", "write-state":
		settings, document, root, original := upgradeStateFixture(t)
		if err := writeUpgradeState(root, "current", settings, document, original); err != nil {
			t.Fatal(err)
		}
		planned := original
		planned.Phase, planned.ArchiveSHA256 = "ready", strings.Repeat("3", 64)
		var observed upgradeState
		action = func() error {
			if operation == "write-state" {
				return writeUpgradeState(root, "current", settings, document, planned)
			}
			var err error
			observed, err = readUpgradeState(root, "current", settings, document)
			return err
		}
		verify = func(operationErr error) {
			if operation == "read-state" && operationErr == nil && !reflect.DeepEqual(observed, original) {
				t.Fatal("journal read acknowledged incomplete operation authority")
			}
			actual, err := readUpgradeState(root, "current", settings, document)
			if err != nil || !reflect.DeepEqual(actual, original) && !reflect.DeepEqual(actual, planned) {
				t.Fatal("filesystem failure lost both complete recovery decisions", err)
			}
			if operation == "write-state" && operationErr == nil && !reflect.DeepEqual(actual, planned) {
				t.Fatal("journal acknowledged an unpublished recovery decision")
			}
			if err := writeUpgradeState(root, "current", settings, document, planned); err != nil {
				t.Fatal("journal publication could not be retried", err)
			}
			if err := cleanupUpgradeStages(root); err != nil {
				t.Fatal("abandoned journal stage could not be cleaned", err)
			}
			entries, err := fs.ReadDir(root.FS(), ".")
			if err != nil || len(entries) != 1 || entries[0].Name() != "current" {
				t.Fatal("completed journal retry retained temporary operation files", err)
			}
		}
	case "files", "single-file":
		source, destination := t.TempDir(), t.TempDir()
		for _, directory := range []string{source, destination} {
			if err := os.Mkdir(filepath.Join(directory, "nested"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "same"), []byte("matching file bytes"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		expected := map[string]string{"same": "matching file bytes", "nested/state": "original state", "new": "restored file"}
		for name, value := range expected {
			if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		for name, value := range map[string]string{"nested/state": "candidate data", "obsolete": "candidate-only file"} {
			if err := os.WriteFile(filepath.Join(destination, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		action = func() error {
			if operation == "single-file" {
				return restoreUpgradeSingleFile(ctx, source, "new", filepath.Join(destination, "new"))
			}
			return restoreUpgradeDirectory(ctx, source, destination, true)
		}
		verify = func(operationErr error) {
			if operationErr != nil {
				if err := action(); err != nil {
					t.Fatal("interrupted file restoration could not be retried", err)
				}
			}
			for name, value := range expected {
				data, err := os.ReadFile(filepath.Join(source, name))
				if err != nil || string(data) != value {
					t.Fatal("file recovery changed its authenticated source", name, err)
				}
				if operation == "single-file" && name != "new" {
					continue
				}
				data, err = os.ReadFile(filepath.Join(destination, name))
				info, statErr := os.Stat(filepath.Join(destination, name))
				if err != nil || statErr != nil || string(data) != value || info.Mode().Perm() != 0600 {
					t.Fatal("acknowledged file recovery lost data or private permissions", name, err, statErr)
				}
			}
			if operation == "files" {
				if _, err := os.Lstat(filepath.Join(destination, "obsolete")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("completed retry retained candidate-only file state", err)
				}
			}
		}
	default:
		t.Fatal("unknown upgrade filesystem operation")
	}
	monitor := testsyscall.Notify(t, number, at, unix.EIO, nil)
	operationErr := action()
	monitor.Stop()
	count := monitor.Calls()
	if at == 0 && operationErr != nil {
		t.Fatal("successful filesystem control failed", operationErr)
	}
	if at != 0 && !monitor.Hit() {
		t.Fatal("filesystem fault was not reached", operation, boundary, at, count)
	}
	verify(operationErr)
	if at == 0 {
		if err := os.WriteFile(os.Getenv("PIPED_UPGRADE_FAULT_REPORT"), []byte(strconv.Itoa(count)), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
