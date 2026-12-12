//go:build linux

package recovery

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"piped/internal/config"
	"piped/internal/store"
	"piped/tests/testsyscall"
)

func TestUpgradePreparationFilesystemFailuresRetainRecoverableInstallation(t *testing.T) {
	for _, scenario := range []string{"stage creation", "snapshot open", "compression flush", "snapshot rewind", "snapshot metadata", "archive open", "archive sync", "archive readback", "ready state write", "ready directory sync"} {
		testsyscall.Run(t, "TestUpgradePreparationKernelFaultHelper", scenario)
	}
}

func TestUpgradePreparationKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	envFile := upgradeKernelInstallation(t)
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(document)
	root, err := openUpgradeRoot(settings, true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	directory := filepath.Join(settings.DataDirectory, upgradeDirectory)
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	number := uintptr(unix.SYS_OPENAT)
	switch scenario {
	case "stage creation":
		number = unix.SYS_MKDIRAT
	case "snapshot rewind":
		number = unix.SYS_LSEEK
	case "snapshot metadata":
		number = unix.SYS_FSTAT
	case "archive sync", "ready directory sync":
		number = unix.SYS_FSYNC
	case "ready state write", "compression flush":
		number = unix.SYS_WRITE
	case "snapshot open", "archive open", "archive readback":
	default:
		t.Fatal("unknown checkpoint preparation fault")
	}
	monitor := testsyscall.NotifyWhen(t, number, func(arguments [6]uint64) bool {
		state, err := readUpgradeState(root, "current", settings, document)
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		if err != nil {
			t.Error("preparation fault fixture could not read its published state", err)
			return false
		}
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Error("preparation fault fixture could not inspect its own directory", err)
			return false
		}
		stage, archive := false, false
		for _, entry := range entries {
			stage = stage || strings.HasPrefix(entry.Name(), ".backup-stage-")
			archive = archive || entry.Name() == state.ID+".piped-backup"
		}
		if scenario == "stage creation" {
			return state.Phase == "creating" && !stage
		}
		descriptor, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
		snapshot := strings.HasPrefix(descriptor, directory+"/.backup-stage-") && strings.HasSuffix(descriptor, "/database.jsonl.gz")
		switch scenario {
		case "snapshot open":
			return state.Phase == "creating" && stage && !archive
		case "snapshot rewind", "snapshot metadata", "compression flush":
			if !snapshot {
				return false
			}
			info, err := os.Stat(descriptor)
			return err == nil && info.Size() > 0
		case "archive open":
			return state.Phase == "creating" && stage && !archive && descriptor == directory
		case "archive sync":
			return descriptor == filepath.Join(directory, state.ID+".piped-backup")
		case "archive readback":
			return state.Phase == "creating" && stage && archive && descriptor == directory
		case "ready state write":
			return archive && strings.HasPrefix(descriptor, directory+"/.state-")
		case "ready directory sync":
			return state.Phase == "ready" && descriptor == directory
		default:
			t.Error("unmatched preparation fault")
			return false
		}
	}, unix.EIO)
	operationErr := PrepareUpgrade(context.Background(), envFile, "v1.0.0-beta7", "v1.0.0", schema)
	monitor.Stop()
	if !monitor.Hit() || operationErr == nil {
		t.Fatal("filesystem failure was not reached or was acknowledged as a complete checkpoint", scenario, monitor.Hit(), operationErr)
	}
	state, err := readUpgradeState(root, "current", settings, document)
	expected := "creating"
	if scenario == "ready directory sync" {
		expected = "ready" // The rename alone did not acknowledge a durable backup.
	}
	if err != nil || state.Phase != expected {
		t.Fatal("failed preparation lost its recoverable decision", state.Phase, expected, err)
	}
	ctx, err := store.WithUpdateAuthority(context.Background(), state.Authority)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	active, guardErr := db.UpdateGuardActive(ctx)
	closeErr := db.Close()
	committed := scenario == "archive readback" || scenario == "ready state write" || scenario == "ready directory sync"
	if guardErr != nil || closeErr != nil || active != committed {
		t.Fatal("failed preparation published or cleared the database guard at the wrong boundary", active, committed, guardErr, closeErr)
	}
	if state.Phase == "ready" {
		_, gate, err := UpgradeStartup(context.Background(), envFile, "v1.0.0")
		if err != nil || gate.AllowRequest("POST", "/api/hosts", "") {
			t.Fatal("a visible rename opened writes without durable preparation", err)
		}
	}
	if err := RollbackUpgrade(context.Background(), envFile); err != nil {
		t.Fatal("failed preparation could not be recovered", err)
	}
	if state.Phase == "ready" {
		if err := CommitUpgrade(context.Background(), envFile, "v1.0.0-beta7"); err != nil {
			t.Fatal(err)
		}
	}
	db, err = store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal("recovered installation remained fenced", err)
	}
	defer db.Close()
	account, err := db.UserByName(context.Background(), "admin")
	if err != nil || account.PasswordHash != "original-password-hash" {
		t.Fatal("failed preparation or recovery lost original credentials", err)
	}
	if err := db.VerifyVault(context.Background(), settings.Vault); err != nil {
		t.Fatal("failed preparation or recovery lost the original vault binding", err)
	}
}

func upgradeKernelInstallation(t *testing.T) string {
	t.Helper()
	installation := filepath.Join(os.Getenv("PIPED_TEST_SYSCALL_DIRECTORY"), "installation")
	if err := os.Mkdir(installation, 0700); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(installation, ".env")
	if err := config.GenerateEnv(envFile); err != nil {
		t.Fatal(err)
	}
	configuration, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	configuration = bytes.ReplaceAll(configuration, []byte("/var/lib/piped"), []byte(installation))
	if err := os.WriteFile(envFile, configuration, 0600); err != nil {
		t.Fatal(err)
	}
	clear(configuration)
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(document)
	db, err := store.OpenDatabase(context.Background(), upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal(err)
	}
	// Credential derivation has its own authentication tests. This fixture
	// verifies exact preservation of the database's already encoded bytes.
	if _, err := db.InitAdmin(context.Background(), "admin", "original-password-hash"); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifyVault(context.Background(), settings.Vault); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return envFile
}

func TestUpgradePreparationRetainsPriorAuthorityWhenPublicationFails(t *testing.T) {
	for _, scenario := range []string{"initial authority", "previous sync", "previous rotation"} {
		testsyscall.Run(t, "TestUpgradeAuthorityPublicationKernelHelper", scenario)
	}
}

func TestUpgradeAuthorityPublicationKernelHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	envFile := upgradeKernelInstallation(t)
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(document)
	root, err := openUpgradeRoot(settings, true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	source, target := "v1.0.0-beta7", "v1.0.0"
	var retained []byte
	if scenario != "initial authority" {
		if err := PrepareUpgrade(ctx, envFile, source, target, schema); err != nil {
			t.Fatal(err)
		}
		if err := CommitUpgrade(ctx, envFile, target); err != nil {
			t.Fatal(err)
		}
		retained, err = root.ReadFile("current")
		if err != nil {
			t.Fatal(err)
		}
		source, target = target, "v1.0.1"
	}
	directory := filepath.Join(settings.DataDirectory, upgradeDirectory)
	number := uintptr(unix.SYS_WRITE)
	if scenario == "previous sync" {
		number = unix.SYS_FSYNC
	} else if scenario == "previous rotation" {
		number = unix.SYS_RENAMEAT
	}
	monitor := testsyscall.NotifyWhen(t, number, func(arguments [6]uint64) bool {
		path, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
		if scenario == "initial authority" {
			return strings.HasPrefix(path, directory+"/.state-")
		}
		return path == directory
	}, unix.EIO)
	operationErr := PrepareUpgrade(ctx, envFile, source, target, schema)
	monitor.Stop()
	if !monitor.Hit() || operationErr == nil {
		t.Fatal("failed checkpoint publication was not reached or was acknowledged", monitor.Hit(), operationErr)
	}
	if scenario == "initial authority" {
		if _, err := root.Lstat("current"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("failed initial publication retained unusable recovery authority", err)
		}
	} else {
		actual, err := root.ReadFile("current")
		if err != nil || !bytes.Equal(actual, retained) {
			t.Fatal("failed preparation discarded its previous complete authority", err)
		}
	}
	db, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal("failed checkpoint publication blocked the unchanged installation", err)
	}
	account, err := db.UserByName(ctx, "admin")
	if err != nil || account.PasswordHash != "original-password-hash" {
		t.Fatal("failed checkpoint publication changed source credentials", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := PrepareUpgrade(ctx, envFile, source, target, schema); err != nil {
		t.Fatal("checkpoint publication could not be retried", err)
	}
	if err := RollbackUpgrade(ctx, envFile); err != nil {
		t.Fatal(err)
	}
	if err := CommitUpgrade(ctx, envFile, source); err != nil {
		t.Fatal(err)
	}
}
