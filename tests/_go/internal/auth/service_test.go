package auth

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"path/filepath"
	"piped/internal/access"
	"piped/tests/testidentity"
	"strings"
	"testing"
	"time"

	"piped/internal/store"
	"piped/tests/testdatabase"
)

func TestLoginKeepsUnknownAndMalformedIdentitiesOnThePasswordWorkPath(t *testing.T) {
	ctx := context.Background()
	driver, dsn := testdatabase.Settings(t)
	db, err := store.OpenDatabase(ctx, store.Config{Driver: driver, DSN: dsn, Path: filepath.Join(t.TempDir(), "data", "piped.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.InitAdmin(ctx, "admin", compatiblePasswordHash); err != nil {
		t.Fatal(err)
	}
	service := New(db)
	for range 2 {
		service.Hasher.slots <- struct{}{}
	}
	for _, username := range []string{"admin", "missing", "invalid username"} {
		if _, _, err := service.Login(ctx, username, "compatibility-password"); !errors.Is(err, ErrBusy) {
			t.Fatalf("%q skipped bounded password work: %v", username, err)
		}
	}
	for range 2 {
		<-service.Hasher.slots
	}
	for _, username := range []string{"missing", "invalid username"} {
		if _, token, err := service.Login(ctx, username, "compatibility-password"); !errors.Is(err, ErrCredentials) || token != "" {
			t.Fatalf("failed identity received a session or distinguishable error: %v", err)
		}
	}
	_, token, err := service.Login(ctx, " ADMIN ", "compatibility-password")
	if err != nil {
		t.Fatal(err)
	}
	actor, err := service.Resolve(ctx, token)
	if err != nil || actor.Username != "admin" || !actor.MatchesPasswordVersion(compatiblePasswordHash) {
		t.Fatalf("existing hashes or normalized sign-in stopped working: %v", err)
	}
}

func TestAccountMutationsPreserveAuthorityAndDataWhenPasswordWorkIsBusy(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "data", "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	admin, err := db.InitAdmin(ctx, "admin", compatiblePasswordHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(ctx, admin, "fixture-session", time.Now().Unix(), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	actor := access.Authenticated(admin, access.SessionIdentity{Hash: "fixture-session"})
	service := &Service{Store: db, Hasher: NewHasher()}
	if cap(service.Hasher.slots) != 2 {
		t.Fatal("password work exceeded its two-operation budget")
	}
	service.Hasher.slots <- struct{}{}
	service.Hasher.slots <- struct{}{}
	if _, err := service.CreateUser(ctx, actor, "new-fixture", "valid-fixture-password"); !errors.Is(err, ErrBusy) {
		t.Fatal("busy account creation was accepted", err)
	}
	if err := service.ChangePassword(ctx, actor, admin.ID, "replacement-fixture-password"); !errors.Is(err, ErrBusy) {
		t.Fatal("busy password change was accepted", err)
	}
	if _, err := service.CreateUser(ctx, actor, "invalid username", "valid-fixture-password"); !errors.Is(err, ErrUsername) {
		t.Fatal("invalid identity reached password work", err)
	}
	users, err := db.Users(ctx, actor)
	if err != nil || len(users) != 1 || users[0].Username != "admin" {
		t.Fatal("failed password work changed accounts", err)
	}
	current, err := db.Session(ctx, "fixture-session", time.Now().Unix())
	if err != nil || !current.MatchesPasswordVersion(compatiblePasswordHash) {
		t.Fatal("failed password work revoked or changed valid authority", err)
	}
	<-service.Hasher.slots
	<-service.Hasher.slots
	created, err := service.CreateUser(ctx, actor, "new-fixture", "valid-fixture-password")
	if err != nil || created.Username != "new-fixture" {
		t.Fatal("valid creation did not recover after capacity returned", err)
	}
	createdAccount, err := db.UserByName(ctx, created.Username)
	if err != nil {
		t.Fatal(err)
	}
	matched, err := service.Hasher.Verify(createdAccount.PasswordHash, "valid-fixture-password")
	if err != nil || !matched {
		t.Fatal("recovered account did not retain its requested password", err)
	}
}

func TestAuthenticationFailuresNeverIssueAuthority(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "piped.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := New(db)
	if _, err := service.InitAdmin(ctx, "invalid name", "valid-password"); !errors.Is(err, ErrUsername) {
		t.Fatal(err)
	}
	if _, err := service.InitAdmin(ctx, "admin", "short"); !errors.Is(err, ErrPassword) {
		t.Fatal(err)
	}
	admin, err := service.InitAdmin(ctx, "admin", "valid-fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Resolve(ctx, "invalid"); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("malformed token accepted", err)
	}
	actor := testidentity.Session(t, db, admin, "reauth-fixture")
	original := testidentity.Account(t, db, admin)
	if err := service.Reauthenticate(ctx, actor, "wrong-password"); !errors.Is(err, ErrCredentials) {
		t.Fatal("wrong password accepted", err)
	}
	if err := db.ChangePassword(ctx, actor, admin.ID, "damaged hash"); err != nil {
		t.Fatal(err)
	}
	actor = testidentity.Session(t, db, admin, "damaged-reauth-fixture")
	if err := service.Reauthenticate(ctx, actor, "valid-fixture-password"); err == nil || errors.Is(err, ErrCredentials) {
		t.Fatal("corrupt hash was reported as a valid password mismatch", err)
	}
	if err := db.ChangePassword(ctx, actor, admin.ID, original.PasswordHash); err != nil {
		t.Fatal(err)
	}
	actor = testidentity.Session(t, db, admin, "recovered-reauth-fixture")
	service.Hasher.slots <- struct{}{}
	service.Hasher.slots <- struct{}{}
	if err := service.Reauthenticate(ctx, actor, "valid-fixture-password"); !errors.Is(err, ErrBusy) {
		t.Fatal("reauthentication bypassed shared work budget", err)
	}
	<-service.Hasher.slots
	<-service.Hasher.slots
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, token, err := service.Login(cancelled, "admin", "valid-fixture-password"); err == nil || token != "" {
		t.Fatal("cancelled authentication issued a token", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := service.Reauthenticate(ctx, actor, "valid-fixture-password"); err == nil || errors.Is(err, ErrCredentials) || errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("unavailable password confirmation was misreported as invalid authority", err)
	}
	if _, token, err := service.Login(ctx, "admin", "valid-fixture-password"); err == nil || token != "" || errors.Is(err, ErrCredentials) {
		t.Fatal("storage failure issued authority or invalidated credentials", err)
	}
}

func TestPasswordChangeDuringVerificationCannotCreateSession(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "piped.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	admin, err := db.InitAdmin(ctx, "admin", compatiblePasswordHash)
	if err != nil {
		t.Fatal(err)
	}
	service := New(db)
	writer, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	type result struct {
		token string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		_, token, err := service.Login(ctx, "admin", "compatibility-password")
		done <- result{token, err}
	}()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for len(service.Hasher.slots) == 0 {
		select {
		case got := <-done:
			t.Fatal("login finished before password work", got.err)
		case <-deadline.C:
			t.Fatal("login did not begin password work")
		case <-tick.C:
		}
	}
	// Verification has read the old hash. Hold the writer lock until that hash
	// changes, then require the subsequent session INSERT to recheck it.
	if _, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE id = ?", "changed-fixture-hash", admin.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if !errors.Is(got.err, ErrCredentials) || got.token != "" {
			t.Fatal("stale password received a session", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("login did not release its storage wait")
	}
	var count int
	if err := writer.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions").Scan(&count); err != nil || count != 0 {
		t.Fatal("stale authentication persisted a session", count, err)
	}
}

func TestUnknownIdentityReferenceUsesTheDocumentedPasswordWorkFormat(t *testing.T) {
	service := New(nil)
	parts := strings.Split(service.dummyHash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" || parts[3] != "m=65536,t=3,p=1" {
		t.Fatal("unknown identity skipped the documented password work format")
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(salt) != 16 {
		t.Fatal("invalid unknown-identity salt", err)
	}
	expected, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(expected) != 32 {
		t.Fatal("invalid unknown-identity comparison target", err)
	}
	if service.dummyHash == New(nil).dummyHash {
		t.Fatal("unknown identity references were reused")
	}
	service.Hasher.slots <- struct{}{}
	service.Hasher.slots <- struct{}{}
	if ok, err := service.Hasher.Verify(service.dummyHash, "fixture-password"); ok || !errors.Is(err, ErrBusy) {
		t.Fatal("unknown identity reference bypassed shared Argon2id work", err)
	}
	<-service.Hasher.slots
	<-service.Hasher.slots
}

func TestSuccessfulReauthenticationAndFailedSessionPersistence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "private", "piped.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user, err := db.InitAdmin(ctx, "admin", compatiblePasswordHash)
	if err != nil {
		t.Fatal(err)
	}
	service := New(db)
	if err := service.Reauthenticate(ctx, testidentity.Session(t, db, user.User, "successful-confirmation"), "compatibility-password"); err != nil {
		t.Fatal("valid confirmation rejected", err)
	}
	if err := db.DeleteSession(ctx, "successful-confirmation"); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec(`CREATE TRIGGER reject_session BEFORE INSERT ON sessions BEGIN SELECT RAISE(ABORT, 'fixture unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	got, token, err := service.Login(ctx, "admin", "compatibility-password")
	if err == nil || errors.Is(err, ErrCredentials) || got.ID != 0 || token != "" {
		t.Fatal("failed session storage returned authority or misreported password", got.ID, len(token), err)
	}
	var count int
	if err := writer.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&count); err != nil || count != 0 {
		t.Fatal("failed login persisted a session", count, err)
	}
}
