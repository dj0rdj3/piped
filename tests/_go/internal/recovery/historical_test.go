package recovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/format"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"piped/internal/auth"
	"piped/internal/config"
	"piped/internal/plugins"
	"piped/internal/store"
	"piped/tests/testdatabase"
)

type beta7RecoveryMetadata struct {
	Commit          string
	Release         string
	Database        store.DatabaseVersion
	User            store.User
	Host            store.Host
	KeyHost         store.Host `json:"key_host"`
	Credential      store.Credential
	Job             store.Job
	Notification    store.NotificationTarget
	RunID           string `json:"run_id"`
	SessionHash     string `json:"session_hash"`
	PersonalKeyHash string `json:"personal_key_hash"`
	ArchiveSHA256   string `json:"archive_sha256"`
	SnapshotSHA256  string `json:"snapshot_sha256"`
	PluginSHA256    string `json:"plugin_sha256"`
	StateSHA256     string `json:"state_sha256"`
}

func beta7FixtureFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "tests", "_go", "internal", "recovery", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func fixtureDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func beta7Metadata(t *testing.T) beta7RecoveryMetadata {
	t.Helper()
	raw := beta7FixtureFile(t, "beta7.json")
	if fixtureDigest(raw) != "34edf5589e0d56d432151e7121d0da06360fdd090a92220d17f8b2a62e942c06" {
		t.Fatal("reviewed beta7 fixture metadata changed")
	}
	var expected beta7RecoveryMetadata
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	// The older snapshot was generated from this exact published commit, not
	// from the current reader with a historical version string substituted.
	if expected.Commit != "952513f4bd81d0184ba294e830a24dc45ecf25e9" || expected.Release != "v1.0.0-beta7" || expected.Database.Format != 1 {
		t.Fatal("fixture does not describe the published beta7 reader")
	}
	return expected
}

func TestHistoricalRecoveryFixturesKeepTheirReviewedProvenanceAndDigests(t *testing.T) {
	expected := beta7Metadata(t)
	if fixtureDigest(beta7FixtureFile(t, "beta7.piped-backup")) != expected.ArchiveSHA256 || fixtureDigest(beta7FixtureFile(t, "beta7-database.jsonl.gz")) != expected.SnapshotSHA256 {
		t.Fatal("historical backup or logical snapshot changed")
	}
	source := beta7FixtureFile(t, "beta7-generator.go.fixture")
	formatted, err := format.Source(source)
	if err != nil || !bytes.Equal(source, formatted) {
		t.Fatal("historical fixture generator must be valid, formatted Go", err)
	}
	if err := store.ValidateSnapshotVersion(expected.Database); err != nil {
		t.Fatal("published database history is no longer supported", err)
	}
}

func TestPublishedBeta7BackupRestoresAllDataAndAuthorityAcrossDatabaseFamilies(t *testing.T) {
	ctx := context.Background()
	expected := beta7Metadata(t)
	driver, dsn := testdatabase.Settings(t)
	target := store.Config{Driver: driver, DSN: dsn}
	archive := filepath.Join("..", "..", "tests", "_go", "internal", "recovery", "fixtures", "beta7.piped-backup")
	env := filepath.Join(t.TempDir(), "restored", ".env")
	if err := Restore(ctx, archive, env, []byte("incorrect fixture passphrase"), target); err == nil {
		t.Fatal("historical archive accepted an incorrect passphrase")
	}
	if _, err := os.Stat(filepath.Dir(env)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed historical restore published an installation", err)
	}
	if err := Restore(ctx, archive, env, []byte("beta7-fixture-recovery-passphrase"), target); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadConfiguration(env)
	if err != nil {
		t.Fatal(err)
	}
	if settings.DatabaseDriver != driver || settings.DatabaseDSN != dsn {
		t.Fatal("restore reused archived database connection settings")
	}
	db, err := store.OpenDatabase(ctx, store.Config{Driver: settings.DatabaseDriver, Path: settings.DatabasePath, DSN: settings.DatabaseDSN})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.VerifyVault(ctx, settings.Vault); err != nil {
		t.Fatal("historical encryption key was not preserved", err)
	}
	service := auth.New(db)
	user, token, err := service.Login(ctx, "beta7-fixture", "beta7-fixture-password")
	if err != nil || !reflect.DeepEqual(user, expected.User) {
		t.Fatal("historical login, account ID or settings changed", err)
	}
	actor, err := service.Resolve(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	// Use an instant inside the original eight-hour lifetime so an expired,
	// incorrectly retained row cannot make this revocation check pass.
	if _, err := db.Session(ctx, expected.SessionHash, expected.User.CreatedAt+60); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("archived browser session survived restore", err)
	}
	key, err := db.ResolveAPIKey(ctx, expected.PersonalKeyHash, time.Now().Unix())
	if err != nil || key.ID != user.ID || key.APIKeyPurpose() != "production" || !reflect.DeepEqual(key.Scopes, []string{store.ScopeHostsRead}) {
		t.Fatal("personal key lost or expanded its authority", err)
	}
	if _, err := db.Jobs(ctx, key); !errors.Is(err, store.ErrForbidden) {
		t.Fatal("restored read-only key gained job access", err)
	}
	if visible, err := db.Hosts(ctx, key); err != nil || len(visible) != 2 {
		t.Fatal("restored personal key lost its permitted host access", err)
	}
	hosts, err := db.Hosts(ctx, actor)
	if err != nil || len(hosts) != 2 {
		t.Fatal("historical hosts missing", len(hosts), err)
	}
	for _, host := range hosts {
		want := expected.Host
		if host.ID == expected.KeyHost.ID {
			want = expected.KeyHost
		}
		if !reflect.DeepEqual(host, want) {
			t.Fatal("historical host metadata changed", host.ID)
		}
	}
	credentials, err := db.Credentials(ctx, actor)
	if err != nil || !reflect.DeepEqual(credentials, []store.Credential{expected.Credential}) {
		t.Fatal("historical credential public identity changed", err)
	}
	jobs, err := db.Jobs(ctx, actor)
	if err != nil || len(jobs) != 1 || jobs[0].ID != expected.Job.ID || !reflect.DeepEqual(jobs[0].SecretNames, []string{"APP_RECOVERY_SECRET"}) || jobs[0].Schedule == nil || jobs[0].Schedule.Enabled || jobs[0].Schedule.Cron != "0 0 * * *" {
		t.Fatal("historical job, secrets or schedule changed", err)
	}
	run, err := db.Run(ctx, actor, expected.RunID)
	if err != nil || run.Status != "succeeded" || len(run.Hosts) != 2 {
		t.Fatal("historical terminal outcomes changed", err)
	}
	for _, host := range hosts {
		chunks, err := db.RunOutput(ctx, actor, run.ID, host.ID, 0)
		if err != nil || len(chunks) != 1 || string(chunks[0].Data) != "historical output kept\n" {
			t.Fatal("historical output changed", host.ID, err)
		}
	}
	packageData, err := os.ReadFile(filepath.Join(settings.PluginDirectory, "history-fixture.piped-plugin"))
	if err != nil || fixtureDigest(packageData) != expected.PluginSHA256 {
		t.Fatal("historical plugin archive changed", err)
	}
	if _, err := plugins.Inspect(packageData); err != nil {
		t.Fatal("historical plugin is no longer structurally readable", err)
	}
	state, err := os.ReadFile(filepath.Join(settings.PluginDataDirectory, "history-fixture", "state.json"))
	if err != nil || fixtureDigest(state) != expected.StateSHA256 {
		t.Fatal("historical plugin files changed", err)
	}
	owner, err := db.AcquireExecutionOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err := owner.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	owned := owner.Context(ctx)
	replay, err := db.AdmitRun(owned, actor, store.RunAdmission{ID: strings.Repeat("2", 32), JobID: expected.Job.ID, Version: expected.Job.Version, RequestID: "beta7-historical-admission"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := replay.(store.ExistingRun); !ok || replay.PublicRun().ID != expected.RunID {
		t.Fatal("historical admission would replay the script")
	}
	admission, err := db.AdmitRun(owned, actor, store.RunAdmission{ID: strings.Repeat("3", 32), JobID: expected.Job.ID, Version: expected.Job.Version, RequestID: "historical-after-restore"})
	if err != nil {
		t.Fatal(err)
	}
	created, ok := admission.(store.CreatedRun)
	if !ok || len(created.Connections) != 2 {
		t.Fatal("historical job could not snapshot restored connections")
	}
	assertPlain := func(purpose string, ciphertext []byte, expected string) {
		t.Helper()
		plain, err := settings.Vault.Open(purpose, ciphertext)
		defer clear(plain)
		if err != nil || string(plain) != expected {
			t.Fatal("historical encrypted value changed", purpose, err)
		}
		if _, err := settings.Vault.Open("unrelated-record", ciphertext); err == nil {
			t.Fatal("restored ciphertext lost its record binding")
		}
	}
	for _, connection := range created.Connections {
		if connection.Host.ID == expected.Host.ID {
			assertPlain("host:"+connection.Host.ID+":password", connection.Password, "beta7-fixture-ssh-password")
			assertPlain("host:"+connection.Host.ID+":sudo-password", connection.SudoPassword, "beta7-fixture-sudo-password")
		} else {
			plain, err := settings.Vault.Open("credential:"+expected.Credential.ID+":secret", connection.Credential)
			if err != nil {
				t.Fatal(err)
			}
			var material struct {
				PrivateKey string `json:"private_key"`
			}
			if err := json.Unmarshal(plain, &material); err != nil {
				clear(plain)
				t.Fatal(err)
			}
			clear(plain)
			signer, err := ssh.ParsePrivateKey([]byte(material.PrivateKey))
			material.PrivateKey = ""
			if err != nil || ssh.FingerprintSHA256(signer.PublicKey()) != expected.Credential.Fingerprint {
				t.Fatal("historical private credential no longer matches its public key", err)
			}
		}
		if len(connection.JobSecrets) != 1 || len(connection.Notifications) != 1 || len(connection.Notifications[0].Secrets) != 1 {
			t.Fatal("historical delegated secret bindings missing")
		}
		assertPlain("job:"+expected.Job.ID+":env:APP_RECOVERY_SECRET", connection.JobSecrets[0].Ciphertext, "beta7-fixture-job-secret-\u2603")
		assertPlain("notification:"+expected.Notification.ID+":secret:WEBHOOK_TOKEN", connection.Notifications[0].Secrets[0].Ciphertext, "beta7-fixture-webhook-secret")
		if err := db.SetRunHost(owned, created.Run.ID, connection.Host.ID, "cancelled", "Fixture never launches remote work", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.FinishRun(owned, created.Run.ID, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkStopped(owned); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	// Re-export through the current writer, then restore across another family
	// boundary. This exercises format 2 archives as well as legacy format 1.
	current := filepath.Join(t.TempDir(), "current.piped-backup")
	if err := Export(ctx, env, current, "v1.0.0-compatibility-test.1", []byte("current-fixture-passphrase")); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(t.TempDir(), "second", ".env")
	if err := Restore(ctx, current, second, []byte("current-fixture-passphrase"), store.Config{Driver: "sqlite"}); err != nil {
		t.Fatal(err)
	}
	secondSettings, err := config.LoadConfiguration(second)
	if err != nil {
		t.Fatal(err)
	}
	secondDB, err := store.Open(ctx, secondSettings.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer secondDB.Close()
	if _, _, err := auth.New(secondDB).Login(ctx, "beta7-fixture", "beta7-fixture-password"); err != nil {
		t.Fatal("current archive lost historical account data", err)
	}
	if err := secondDB.VerifyVault(ctx, secondSettings.Vault); err != nil {
		t.Fatal("current archive lost historical encryption", err)
	}
}
