//go:build linux

package recovery

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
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

func TestUpgradeRestoreFilesystemFailuresRemainFencedAndRetryable(t *testing.T) {
	for _, scenario := range []string{"stage creation", "archive open", "extraction", "validation", "restoring state", "snapshot open", "plugins", "plugin data", "certificate roots", "official identities", "restored state", "commit state"} {
		testsyscall.Run(t, "TestUpgradeRestoreKernelFaultHelper", scenario)
	}
}

func TestUpgradeRestoreKernelFaultHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	envFile := upgradeKernelInstallation(t)
	installation := filepath.Dir(envFile)
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	server.Close()
	ca := filepath.Join(installation, "homelab-ca.pem")
	configuration, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(configuration, []byte("PIPED_PLUGIN_CA_FILE=\n")) != 1 {
		t.Fatal("CA fixture must select exactly one setting")
	}
	configuration = bytes.Replace(configuration, []byte("PIPED_PLUGIN_CA_FILE=\n"), []byte("PIPED_PLUGIN_CA_FILE="+ca+"\n"), 1)
	if err := os.WriteFile(envFile, configuration, 0600); err != nil {
		t.Fatal(err)
	}
	clear(configuration)
	settings, document, err := config.LoadConfigurationDocument(envFile)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(document)
	originals := map[string][]byte{
		filepath.Join(settings.PluginDirectory, "example.piped-plugin"):     []byte("original package"),
		filepath.Join(settings.PluginDataDirectory, "example", "state"):     []byte("original private state"),
		filepath.Join(settings.DataDirectory, ".piped-plugins-source.json"): []byte("original official identity"),
		ca: certificate,
	}
	for name, contents := range originals {
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	schema, err := store.SchemaFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := PrepareUpgrade(ctx, envFile, "v1.0.0-beta7", "v1.0.0", schema); err != nil {
		t.Fatal(err)
	}
	root, err := openUpgradeRoot(settings, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	state, err := readUpgradeState(root, "current", settings, document)
	if err != nil {
		t.Fatal(err)
	}
	originalArchive, err := root.ReadFile(state.ID + ".piped-backup")
	if err != nil {
		t.Fatal(err)
	}
	defer clear(originalArchive)
	for name := range originals {
		if err := os.WriteFile(name, []byte("candidate bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	directory := filepath.Join(settings.DataDirectory, upgradeDirectory)
	number := uintptr(unix.SYS_OPENAT)
	switch scenario {
	case "stage creation":
		number = unix.SYS_MKDIRAT
	case "validation":
		number = unix.SYS_READ
	case "restoring state", "restored state", "commit state":
		number = unix.SYS_WRITE
	}
	monitor := testsyscall.NotifyWhen(t, number, func(arguments [6]uint64) bool {
		current, err := readUpgradeState(root, "current", settings, document)
		if err != nil {
			t.Error("restore fault fixture lost its decision", err)
			return false
		}
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Error("restore fault fixture cannot inspect its staging directory", err)
			return false
		}
		stage := ""
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".restore-stage-") {
				stage = filepath.Join(directory, entry.Name())
			}
		}
		descriptor, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
		switch scenario {
		case "stage creation":
			return current.Phase == "ready" && stage == ""
		case "archive open":
			return stage != "" && descriptor == directory
		case "extraction":
			return stage != "" && descriptor == stage
		case "validation":
			return stage != "" && descriptor == filepath.Join(stage, "manifest.json")
		case "restoring state":
			return current.Phase == "ready" && stage != "" && strings.HasPrefix(descriptor, directory+"/.state-")
		case "snapshot open":
			// The first absolute open after the restoring decision reads the
			// authenticated SQL snapshot; extraction has already completed.
			return current.Phase == "restoring" && int64(arguments[0]) == unix.AT_FDCWD
		case "plugins":
			return current.Phase == "restoring" && descriptor == settings.PluginDirectory
		case "plugin data":
			return current.Phase == "restoring" && descriptor == settings.PluginDataDirectory
		case "certificate roots":
			return current.Phase == "restoring" && stage != "" && descriptor == stage
		case "official identities":
			return current.Phase == "restoring" && descriptor == filepath.Join(stage, "official")
		case "restored state":
			return current.Phase == "restoring" && strings.HasPrefix(descriptor, directory+"/.state-")
		case "commit state":
			return current.Phase == "ready" && strings.HasPrefix(descriptor, directory+"/.state-")
		default:
			t.Error("unknown restore fault scenario", scenario)
			return false
		}
	}, unix.EIO)
	var operationErr error
	if scenario == "commit state" {
		operationErr = CommitUpgrade(ctx, envFile, "v1.0.0")
	} else {
		operationErr = RollbackUpgrade(ctx, envFile)
	}
	monitor.Stop()
	if !monitor.Hit() || operationErr == nil {
		t.Fatal("restore failure was not reached or was acknowledged as complete", scenario, monitor.Hit(), operationErr)
	}
	status, err := InspectUpgrade(envFile)
	if err != nil || status.Phase != "ready" && status.Phase != "restoring" {
		t.Fatal("failed restore lost its durable retry decision", status.Phase, err)
	}
	ordinary, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
	if ordinary != nil {
		ordinary.Close()
		t.Fatal("failed restore admitted ordinary database access")
	}
	if !errors.Is(err, store.ErrUpdateInProgress) {
		t.Fatal("failed restore lost its database fence", err)
	}
	if err := RollbackUpgrade(ctx, envFile); err != nil {
		t.Fatal("failed restore could not be retried", err)
	}
	for name, expected := range originals {
		actual, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(actual, expected) {
			t.Fatal("retried restore lost original installation bytes", name, err)
		}
	}
	actualArchive, err := root.ReadFile(state.ID + ".piped-backup")
	if err != nil || !bytes.Equal(actualArchive, originalArchive) {
		t.Fatal("failed restore changed its authenticated recovery source", err)
	}
	clear(actualArchive)
	if err := CommitUpgrade(ctx, envFile, "v1.0.0-beta7"); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDatabase(ctx, upgradeStoreConfig(settings))
	if err != nil {
		t.Fatal("retried rollback could not resume the source", err)
	}
	defer db.Close()
	account, err := db.UserByName(ctx, "admin")
	if err != nil || account.PasswordHash != "original-password-hash" {
		t.Fatal("retried rollback lost original credentials", err)
	}
	if err := db.VerifyVault(ctx, settings.Vault); err != nil {
		t.Fatal("retried rollback lost its deployment key binding", err)
	}
}

func TestUpgradePrivateStateRejectsReplacementAndPermissionRaces(t *testing.T) {
	for _, scenario := range []string{"directory replacement", "directory permissions", "state replacement", "state permissions"} {
		testsyscall.Run(t, "TestUpgradeStateIdentityKernelHelper", scenario)
	}
}

func TestUpgradeStateIdentityKernelHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	settings, document, root, state := upgradeStateFixture(t)
	if err := writeUpgradeState(root, "current", settings, document, state); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(settings.DataDirectory, upgradeDirectory)
	directoryRace := strings.HasPrefix(scenario, "directory ")
	wanted := directory
	name := filepath.Join(directory, "current")
	if directoryRace {
		wanted, name = settings.DataDirectory, directory
	}
	original, err := root.ReadFile("current")
	if err != nil {
		t.Fatal(err)
	}
	monitor := testsyscall.NotifyWhen(t, unix.SYS_OPENAT, func(arguments [6]uint64) bool {
		path, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
		if path != wanted {
			return false
		}
		if strings.HasSuffix(scenario, "permissions") {
			if err := os.Chmod(name, 0755); err != nil {
				t.Error(err)
			}
		} else {
			if err := os.Rename(name, name+".retained"); err != nil {
				t.Error(err)
			}
			if directoryRace {
				if err := os.Mkdir(name, 0700); err != nil {
					t.Error(err)
				}
			} else if err := os.WriteFile(name, original, 0600); err != nil {
				t.Error(err)
			}
		}
		return true
	}, 0)
	var operationErr error
	if directoryRace {
		opened, err := openUpgradeRoot(settings, false)
		operationErr = err
		if opened != nil {
			opened.Close()
		}
	} else {
		_, operationErr = readUpgradeState(root, "current", settings, document)
	}
	monitor.Stop()
	if !monitor.Hit() || operationErr == nil || !strings.Contains(operationErr.Error(), "changed while opening") {
		t.Fatal("private recovery state accepted a replaced or newly public identity", monitor.Hit(), operationErr)
	}
	actual, err := root.ReadFile("current")
	if scenario == "state replacement" {
		actual, err = root.ReadFile("current.retained")
	}
	if err != nil || !bytes.Equal(actual, original) {
		t.Fatal("identity rejection changed the retained encrypted recovery state", err)
	}
}

func TestUpgradeFileCancellationRetainsSourcesAndPermitsRetry(t *testing.T) {
	for _, scenario := range []string{"copy", "prune"} {
		testsyscall.Run(t, "TestUpgradeFileCancellationKernelHelper", scenario)
	}
}

func TestUpgradeFileCancellationKernelHelper(t *testing.T) {
	scenario := os.Getenv("PIPED_TEST_SYSCALL_FAULT")
	if scenario == "" {
		return
	}
	source, target := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "new"), []byte("original private data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "obsolete"), []byte("candidate private data"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitor := testsyscall.NotifyWhen(t, unix.SYS_GETDENTS64, func(arguments [6]uint64) bool {
		path, _ := os.Readlink("/proc/self/fd/" + strconv.FormatUint(arguments[0], 10))
		wanted := source
		if scenario == "prune" {
			wanted = target
			if _, err := os.Stat(filepath.Join(target, "new")); err != nil {
				return false
			}
		}
		if path != wanted {
			return false
		}
		cancel()
		return true
	}, 0)
	operationErr := restoreUpgradeDirectory(ctx, source, target, true)
	monitor.Stop()
	if !monitor.Hit() || !errors.Is(operationErr, context.Canceled) {
		t.Fatal("file cancellation was missed or acknowledged as complete", monitor.Hit(), operationErr)
	}
	if contents, err := os.ReadFile(filepath.Join(target, "obsolete")); err != nil || string(contents) != "candidate private data" {
		t.Fatal("cancellation proceeded to remove candidate files", err)
	}
	if scenario == "copy" {
		if _, err := os.Stat(filepath.Join(target, "new")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("cancelled copy still installed source files", err)
		}
	}
	if err := restoreUpgradeDirectory(context.Background(), source, target, true); err != nil {
		t.Fatal("cancelled reconciliation could not be retried", err)
	}
	for _, directory := range []string{source, target} {
		if contents, err := os.ReadFile(filepath.Join(directory, "new")); err != nil || string(contents) != "original private data" {
			t.Fatal("cancellation or retry changed the authenticated source", directory, err)
		}
	}
	if _, err := os.Stat(filepath.Join(target, "obsolete")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed retry retained obsolete candidate files", err)
	}
}
