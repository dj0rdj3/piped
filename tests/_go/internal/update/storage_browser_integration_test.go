package update

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"piped/internal/auth"
	"piped/internal/config"
	"piped/internal/store"
)

// An isolated fixture for real-browser inspection, never the checkout database.
// No SSH script is executed; public domain operations seed completed history.
func TestStorageAndHistoryBrowserFixture(t *testing.T) {
	if os.Getenv("PIPED_STORAGE_BROWSER_TESTS") != "1" {
		t.Skip("explicit interactive browser fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	listen := "127.0.0.1:" + loopbackFixturePort(t)
	origin := "http://" + listen
	directory, configuration, token := initializedDataFixture(t, listen, origin)
	configuration = bytes.ReplaceAll(configuration, []byte("PIPED_PLUGIN_DIRECTORY=/var/lib/piped/plugins"), []byte("PIPED_PLUGIN_DIRECTORY="))
	configuration = bytes.ReplaceAll(configuration, []byte("PIPED_PLUGIN_DATA_DIRECTORY=/var/lib/piped/plugin-data"), []byte("PIPED_PLUGIN_DATA_DIRECTORY="))
	// Force pressure through an ordinary supported operator setting, never by
	// filling host storage. The app must still permit login and history reads.
	configuration = bytes.ReplaceAll(configuration, []byte("PIPED_MIN_FREE_DISK_MIB=256"), []byte("PIPED_MIN_FREE_DISK_MIB=1048576"))
	if err := os.WriteFile(filepath.Join(directory, ".env"), configuration, 0600); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadFileConfiguration(filepath.Join(directory, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, filepath.Join(directory, "piped.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.VerifyVault(ctx, settings.Vault); err != nil {
		t.Fatal(err)
	}
	actor, err := auth.New(db).Resolve(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	hostID, jobID, runID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	if _, err := db.SaveHost(ctx, actor, store.Host{ID: hostID, Name: "History host", Address: "localhost", Port: 22, Username: "fixture"}, settings.Vault.Seal("host:"+hostID+":password", []byte("synthetic-password")), nil, true); err != nil {
		t.Fatal(err)
	}
	job, err := db.SaveJob(ctx, actor, store.Job{ID: jobID, Name: "History window fixture", Script: "echo synthetic", HostIDs: []string{hostID}, ExecutionMode: "sequential"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdmitRun(ctx, actor, store.RunAdmission{ID: runID, RequestID: "browser-history", JobID: job.ID, Version: job.Version}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	output.WriteString("BEGIN HISTORICAL OUTPUT\n")
	for index := range 50000 {
		fmt.Fprintf(&output, "History line %05d: bounded browser windows preserve persisted bytes.\n", index)
	}
	output.WriteString("END HISTORICAL OUTPUT\n")
	data := output.Bytes()
	for len(data) > 0 {
		count := min(len(data), 65536)
		if err := db.AppendOutput(ctx, runID, hostID, data[:count]); err != nil {
			t.Fatal(err)
		}
		data = data[count:]
	}
	code := 0
	if err := db.SetRunHost(ctx, runID, hostID, "succeeded", "", &code); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(ctx, runID, "succeeded"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	binary := buildReleaseFixture(t, "development")
	deployment := &nativeDeployment{binary: binary, pending: binary + ".update-pending", env: append(os.Environ(), "PIPED_ENV_FILE="+filepath.Join(directory, ".env"), "GOMEMLIMIT=768MiB", "GOMAXPROCS=2")}
	if err := deployment.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := deployment.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := waitReady(ctx, func() bool {
		select {
		case <-deployment.done:
			t.Fatal("owned browser fixture exited before startup")
		default:
		}
		response, err := healthClient().Get(origin + "/api/ready")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		return response.StatusCode == http.StatusServiceUnavailable
	}); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(directory, "browser-finished")
	t.Logf("STORAGE BROWSER READY: %s; synthetic account update-fixture; history bytes=%d; completion marker=%s", origin, output.Len(), marker)
	if err := waitReady(ctx, func() bool { _, err := os.Stat(marker); return err == nil }); err != nil {
		t.Fatal(err)
	}
}
