package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const composeOldImage = "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
const composeOldDigest = "ghcr.io/dj0rdj3/piped@sha256:1111111111111111111111111111111111111111111111111111111111111111"
const composeNewDigest = "ghcr.io/dj0rdj3/piped@sha256:2222222222222222222222222222222222222222222222222222222222222222"

func composeDocumentFixture(project, image string) []byte {
	return []byte(fmt.Sprintf(`{
  "x-piped-update": {
    "format": 1,
    "project": %q
  },
  "services": {
    "piped": {
      "image": %q
    },
    "piped-updater": {
      "image": %q
    }
  }
}
`, project, image, image))
}

func composeDirectoryFixture(t *testing.T) string {
	t.Helper()
	directory := privateDirectory(t)
	if err := os.WriteFile(filepath.Join(directory, "compose.yaml"), []byte("services:\n  piped: {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return directory
}

func composeContainerFixture(t *testing.T, directory string) containerInfo {
	t.Helper()
	info := containerFixture(t, oldContainerID, "piped", "", true)
	info.Image = composeOldImage
	labels := map[string]string{
		"com.docker.compose.project":              "homelab",
		"com.docker.compose.service":              "piped",
		"com.docker.compose.container-number":     "1",
		"com.docker.compose.oneoff":               "False",
		"com.docker.compose.project.working_dir":  directory,
		"com.docker.compose.project.config_files": filepath.Join(directory, "compose.yaml"),
		"io.piped.compose.updates":                "true",
		"deployment":                              "preserved",
	}
	data, err := json.Marshal(labels)
	if err != nil {
		t.Fatal(err)
	}
	info.Config["Labels"] = data
	return info
}

type composeEngineFixture struct {
	old       containerInfo
	calls     []string
	renamed   bool
	created   bool
	started   bool
	deleted   bool
	unhealthy bool
	failure   string
}

func composeDeploymentFixture(t *testing.T) (*dockerDeployment, *composeEngineFixture) {
	t.Helper()
	directory := composeDirectoryFixture(t)
	engine := &composeEngineFixture{old: composeContainerFixture(t, directory)}
	var deployment *dockerDeployment
	deployment = dockerFixture(t, func(r *http.Request) (int, string) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.57")
		engine.calls = append(engine.calls, r.Method+" "+path)
		if path == engine.failure {
			return 503, "fixture unavailable"
		}
		if strings.HasPrefix(path, "/containers/piped-update-check-") {
			if r.Method == http.MethodDelete {
				return 204, ""
			}
			return 200, archiveMetadata(t, Metadata{Version: "v1.0.1", Schema: strings.Repeat("a", 64)})
		}
		switch r.Method + " " + path {
		case "GET /containers/piped/json":
			if engine.created {
				current := containerFixture(t, newContainerID, "piped", deployment.journal.Nonce, engine.started)
				if engine.unhealthy {
					current.State.Health.Status = "unhealthy"
				}
				return 200, encodeFixture(t, current)
			}
			if engine.renamed {
				return 404, "absent"
			}
			return 200, encodeFixture(t, engine.old)
		case "GET /containers/" + oldContainerID + "/json":
			old := engine.old
			if engine.renamed {
				old.Name = "/piped-previous-aaaaaaaaaaaa"
			}
			return 200, encodeFixture(t, old)
		case "GET /images/" + composeOldImage + "/json":
			return 200, encodeFixture(t, map[string]any{"Id": composeOldImage, "RepoDigests": []string{composeOldDigest}})
		case "POST /images/create":
			return 200, `{"status":"downloaded"}`
		case "GET /images/" + composeNewDigest + "/json", "GET /images/" + imageID + "/json":
			return 200, encodeFixture(t, map[string]any{"Id": imageID, "RepoDigests": []string{composeNewDigest}})
		case "POST /containers/" + oldContainerID + "/stop":
			engine.old.State.Running = false
		case "POST /containers/" + oldContainerID + "/rename":
			engine.renamed = r.URL.Query().Get("name") != "piped"
		case "POST /containers/create":
			if r.URL.Query().Get("name") == "piped" {
				engine.created = true
			}
		case "POST /containers/piped/start":
			engine.started = true
			if !engine.created {
				engine.old.State.Running = true
			}
		case "DELETE /containers/" + newContainerID:
			engine.created = false
		case "DELETE /containers/" + oldContainerID:
			engine.deleted = true
		default:
			if !strings.HasSuffix(path, "/disconnect") && !strings.HasSuffix(path, "/connect") {
				t.Errorf("unexpected Compose updater request: %s %s", r.Method, path)
				return 500, "unexpected request"
			}
		}
		return 200, `{}`
	})
	deployment.composeDirectory = directory
	return deployment, engine
}

func prepareComposeFixture(t *testing.T, deployment *dockerDeployment) {
	t.Helper()
	if err := deployment.Prepare(preparedFixtureContext(t, context.Background(), deployment, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
}

func TestComposeUpdatePinsBothImagesWithoutEditingTheBaseManifest(t *testing.T) {
	d, engine := composeDeploymentFixture(t)
	base := filepath.Join(d.composeDirectory, "compose.yaml")
	before, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	prepareComposeFixture(t, d)
	path := filepath.Join(d.composeDirectory, "compose.override.yaml")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("verification published a desired image before replacement", err)
	}
	var recorded dockerJournal
	journal, err := os.ReadFile(d.pending)
	if err != nil || json.Unmarshal(journal, &recorded) != nil || recorded.Compose == nil {
		t.Fatal("missing durable Compose recovery intent", err)
	}
	if !bytes.Equal(recorded.Compose.After, composeDocumentFixture("homelab", composeNewDigest)) || !bytes.Equal(recorded.Compose.Rollback, composeDocumentFixture("homelab", composeOldDigest)) {
		t.Fatal("journal does not contain the verified new and previous immutable images")
	}
	if err := d.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Replace(context.Background()); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, composeDocumentFixture("homelab", composeNewDigest)) {
		t.Fatal("replacement did not publish both desired images", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("image override is not private", err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Healthy(context.Background(), "v1.0.1"); err != nil || !engine.deleted {
		t.Fatal("healthy replacement did not commit", err)
	}
	retained, err := os.ReadFile(base)
	if err != nil || !bytes.Equal(retained, before) {
		t.Fatal("updater rewrote the operator's base manifest", err)
	}
}

func TestComposeRollbackRestoresThePreviousDesiredImageAcrossInterruption(t *testing.T) {
	for _, stage := range []string{"prepared", "stopped", "replaced", "started"} {
		t.Run(stage, func(t *testing.T) {
			d, engine := composeDeploymentFixture(t)
			prepareComposeFixture(t, d)
			if stage != "prepared" {
				if err := d.Stop(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "replaced" || stage == "started" {
				if err := d.Replace(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "started" {
				if err := d.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			// Reconstruct coordinator state solely from its durable record.
			journal, err := os.ReadFile(d.pending)
			if err != nil {
				t.Fatal(err)
			}
			d.journal = dockerJournal{}
			if err := json.Unmarshal(journal, &d.journal); err != nil {
				t.Fatal(err)
			}
			if err := d.validateComposeRecovery(); err != nil {
				t.Fatal(err)
			}
			if err := d.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			pin, err := os.ReadFile(filepath.Join(d.composeDirectory, "compose.override.yaml"))
			if err != nil || !bytes.Equal(pin, composeDocumentFixture("homelab", composeOldDigest)) || engine.renamed || engine.created || !engine.old.State.Running || engine.deleted {
				t.Fatal("rollback lost the old application or its desired image", err)
			}
		})
	}
}

func TestComposeOperatorEditsAreNeverOverwritten(t *testing.T) {
	for _, stage := range []string{"stop", "replace", "commit", "rollback"} {
		t.Run(stage, func(t *testing.T) {
			d, engine := composeDeploymentFixture(t)
			prepareComposeFixture(t, d)
			if stage == "commit" || stage == "rollback" {
				if err := d.Stop(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := d.Replace(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := d.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(d.composeDirectory, "compose.override.yaml")
			operator := []byte("services:\n  unrelated: {}\n")
			if err := os.WriteFile(path, operator, 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch stage {
			case "stop":
				err = d.Stop(context.Background())
			case "replace":
				err = d.Replace(context.Background())
			case "commit":
				err = d.Healthy(context.Background(), "v1.0.1")
			case "rollback":
				err = d.Rollback(context.Background())
			}
			retained, readErr := os.ReadFile(path)
			if err == nil || readErr != nil || !bytes.Equal(operator, retained) || engine.deleted {
				t.Fatal("operator edit was lost or acknowledged as committed", err, readErr)
			}
			if _, err := os.Stat(d.pending); err != nil {
				t.Fatal("conflicting edit consumed recovery intent", err)
			}
		})
	}
}

func TestComposePreparationRejectsUnmanagedProjectsAndUnsafeOverridesBeforeStopping(t *testing.T) {
	for _, scenario := range []string{
		"missing opt-in", "wrong directory", "wrong files", "one-off", "replica", "wrong service", "invalid project", "missing flag", "not Compose",
		"public pin", "symlink pin", "oversized pin", "custom override", "different project", "different desired image", "duplicate keys",
		"old image unavailable", "invalid old image", "project mounted in app", "state mounted in app", "relative state", "public directory", "invalid labels", "new digest unavailable",
	} {
		t.Run(scenario, func(t *testing.T) {
			d, engine := composeDeploymentFixture(t)
			var labels map[string]string
			if err := json.Unmarshal(engine.old.Config["Labels"], &labels); err != nil {
				t.Fatal(err)
			}
			pin := filepath.Join(d.composeDirectory, "compose.override.yaml")
			switch scenario {
			case "missing opt-in":
				delete(labels, "io.piped.compose.updates")
			case "wrong directory":
				labels["com.docker.compose.project.working_dir"] = "/another/project"
			case "wrong files":
				labels["com.docker.compose.project.config_files"] += ",/arbitrary/override.yaml"
			case "one-off":
				labels["com.docker.compose.oneoff"] = "True"
			case "replica":
				labels["com.docker.compose.container-number"] = "2"
			case "wrong service":
				labels["com.docker.compose.service"] = "piped-updater"
			case "invalid project":
				labels["com.docker.compose.project"] = "../other"
			case "missing flag":
				d.composeDirectory = ""
			case "not Compose":
				delete(labels, "com.docker.compose.project")
			case "public pin":
				if err := os.WriteFile(pin, composeDocumentFixture("homelab", composeOldDigest), 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink pin":
				outside := filepath.Join(privateDirectory(t), "outside")
				if err := os.WriteFile(outside, []byte("must remain untouched"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, pin); err != nil {
					t.Fatal(err)
				}
			case "oversized pin":
				if err := os.WriteFile(pin, bytes.Repeat([]byte{'x'}, 4097), 0600); err != nil {
					t.Fatal(err)
				}
			case "custom override", "different project", "different desired image", "duplicate keys":
				data := []byte("services:\n  database: {}\n")
				if scenario == "different project" {
					data = composeDocumentFixture("another-project", composeOldDigest)
				}
				if scenario == "different desired image" {
					data = composeDocumentFixture("homelab", composeNewDigest)
				}
				if scenario == "duplicate keys" {
					data = bytes.Replace(composeDocumentFixture("homelab", composeOldDigest), []byte(`"format": 1,`), []byte(`"format": 0, "format": 1,`), 1)
				}
				if err := os.WriteFile(pin, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "old image unavailable":
				engine.failure = "/images/" + composeOldImage + "/json"
			case "invalid old image":
				engine.old.Image = "mutable:tag"
			case "project mounted in app":
				engine.old.Mounts = []containerMount{{Type: "bind", Source: filepath.Dir(d.composeDirectory), Destination: "/operator"}}
			case "state mounted in app":
				engine.old.Mounts = []containerMount{{Type: "bind", Source: filepath.Dir(d.pending), Destination: "/updater-state"}}
			case "relative state":
				d.pending = "relative/update.json"
			case "public directory":
				if err := os.Chmod(d.composeDirectory, 0777); err != nil {
					t.Fatal(err)
				}
			case "new digest unavailable":
				engine.failure = "/images/" + composeNewDigest + "/json"
			}
			encoded, err := json.Marshal(labels)
			if err != nil {
				t.Fatal(err)
			}
			engine.old.Config["Labels"] = encoded
			if scenario == "invalid labels" {
				engine.old.Config["Labels"] = json.RawMessage(`[]`)
			}
			before, _ := os.ReadFile(pin)
			err = d.Prepare(preparedFixtureContext(t, context.Background(), d, "v1.0.1"), Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})
			if err == nil || !engine.old.State.Running || engine.renamed || engine.created || engine.deleted {
				t.Fatal("unsafe Compose preparation affected the running service", err)
			}
			after, _ := os.ReadFile(pin)
			if !bytes.Equal(before, after) {
				t.Fatal("rejected preparation changed existing operator files")
			}
		})
	}
}

func TestComposeImagePinsRequireMatchingOfficialRegistryIdentities(t *testing.T) {
	for _, scenario := range []string{"malformed", "changed ID", "no digest", "unrelated digest", "valid"} {
		t.Run(scenario, func(t *testing.T) {
			d := dockerFixture(t, func(r *http.Request) (int, string) {
				if r.URL.Path != "/v1.57/images/"+imageID+"/json" {
					t.Error("unexpected image lookup", r.URL.Path)
				}
				if scenario == "malformed" {
					return 200, `{`
				}
				id := imageID
				if scenario == "changed ID" {
					id = composeOldImage
				}
				digests := []string{}
				if scenario == "unrelated digest" || scenario == "valid" {
					digests = append(digests, "evil.example/piped@sha256:"+strings.Repeat("1", 64))
				}
				if scenario == "valid" {
					digests = append(digests, composeNewDigest)
				}
				return 200, encodeFixture(t, map[string]any{"Id": id, "RepoDigests": digests})
			})
			actual, err := d.imageDigest(context.Background(), imageID)
			if scenario == "valid" {
				if err != nil || actual != composeNewDigest {
					t.Fatal("verified official digest was lost", actual, err)
				}
			} else if err == nil || actual != "" {
				t.Fatal("unverified image was accepted", actual, err)
			}
		})
	}
}

func TestComposeRepeatedUpdatesAndStateErrorsKeepRecoveryIntent(t *testing.T) {
	d, engine := composeDeploymentFixture(t)
	path := filepath.Join(d.composeDirectory, "compose.override.yaml")
	if err := os.WriteFile(path, composeDocumentFixture("homelab", composeOldDigest), 0600); err != nil {
		t.Fatal(err)
	}
	var labels map[string]string
	if err := json.Unmarshal(engine.old.Config["Labels"], &labels); err != nil {
		t.Fatal(err)
	}
	labels["com.docker.compose.project.config_files"] += "," + path
	engine.old.Config["Labels"] = json.RawMessage(encodeFixture(t, labels))
	engine.old.Mounts = []containerMount{{Type: "volume", Name: "private-data", Source: "/var/lib/docker/volumes/private-data/_data", Destination: "/var/lib/piped", RW: true}}
	engine.old.HostConfig["Binds"] = json.RawMessage(`["private-data:/var/lib/piped"]`)
	prepareComposeFixture(t, d)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(context.Background()); err == nil || !engine.old.State.Running {
		t.Fatal("unsafe pin permissions were ignored", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(d.composeDirectory, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(context.Background()); err == nil || !engine.old.State.Running {
		t.Fatal("missing project was ignored", err)
	}
	d.pending = filepath.Join(d.pending, "missing", "journal")
	if err := d.saveJournal(); err == nil {
		t.Fatal("missing recovery parent was acknowledged")
	}
	d.journal.Compose = nil
	if err := d.composeState(nil, false, false); err != nil {
		t.Fatal("ordinary Docker operation required a Compose state", err)
	}
}

func TestComposeRecoveryRejectsInvalidOrMismatchedIntent(t *testing.T) {
	for _, scenario := range []string{"missing flag", "missing intent", "invalid project", "invalid service", "oversized", "invalid before", "invalid after", "missing previous", "invalid previous"} {
		t.Run(scenario, func(t *testing.T) {
			d, _ := composeDeploymentFixture(t)
			prepareComposeFixture(t, d)
			switch scenario {
			case "missing flag":
				d.composeDirectory = ""
			case "missing intent":
				d.journal.Compose = nil
			case "invalid project":
				d.journal.Compose.Project = "../other"
			case "invalid service":
				d.journal.Compose.Service = "piped-updater"
			case "oversized":
				d.journal.Compose.Before = bytes.Repeat([]byte{'x'}, 4097)
			case "invalid before":
				d.journal.Compose.Before = []byte(`{}`)
			case "invalid after":
				d.journal.Compose.After = []byte(`{}`)
			case "missing previous":
				d.journal.Compose.Rollback = nil
			case "invalid previous":
				d.journal.Compose.Rollback = []byte(`{"services":`)
			}
			if err := d.validateComposeRecovery(); err == nil {
				t.Fatal("unsafe recovery intent accepted")
			}
		})
	}
	d, _ := composeDeploymentFixture(t)
	d.composeDirectory = ""
	if err := d.validateComposeRecovery(); err != nil {
		t.Fatal("ordinary Docker recovery was rejected", err)
	}
}

func TestComposeProjectAndBaseFileMustBeSafe(t *testing.T) {
	for _, scenario := range []string{"relative", "absent", "symlink", "public directory", "missing base", "symlink base", "public base"} {
		t.Run(scenario, func(t *testing.T) {
			directory := composeDirectoryFixture(t)
			switch scenario {
			case "relative":
				directory = "relative/project"
			case "absent":
				directory = filepath.Join(directory, "absent")
			case "symlink":
				link := filepath.Join(privateDirectory(t), "link")
				if err := os.Symlink(directory, link); err != nil {
					t.Fatal(err)
				}
				directory = link
			case "public directory":
				if err := os.Chmod(directory, 0777); err != nil {
					t.Fatal(err)
				}
			case "missing base", "symlink base":
				if err := os.Remove(filepath.Join(directory, "compose.yaml")); err != nil {
					t.Fatal(err)
				}
				if scenario == "symlink base" {
					if err := os.Symlink("/does-not-exist", filepath.Join(directory, "compose.yaml")); err != nil {
						t.Fatal(err)
					}
				}
			case "public base":
				if err := os.Chmod(filepath.Join(directory, "compose.yaml"), 0666); err != nil {
					t.Fatal(err)
				}
			}
			root, err := composeRoot(directory)
			if err == nil {
				root.Close()
				t.Fatal("unsafe Compose project accepted")
			}
		})
	}
}

func TestComposeRollbackKeepsRecoveryWhenReplacementOwnershipIsUncertain(t *testing.T) {
	for _, scenario := range []string{"inspection unavailable", "different project", "invalid labels"} {
		t.Run(scenario, func(t *testing.T) {
			d, engine := composeDeploymentFixture(t)
			prepareComposeFixture(t, d)
			if err := d.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := d.Replace(context.Background()); err != nil {
				t.Fatal(err)
			}
			if scenario == "inspection unavailable" {
				engine.failure = "/containers/piped/json"
			} else if scenario == "invalid labels" {
				engine.old.Config["Labels"] = json.RawMessage(`[]`)
			} else {
				var labels map[string]string
				if err := json.Unmarshal(engine.old.Config["Labels"], &labels); err != nil {
					t.Fatal(err)
				}
				labels["com.docker.compose.project"] = "different"
				engine.old.Config["Labels"] = json.RawMessage(encodeFixture(t, labels))
			}
			if err := d.Rollback(context.Background()); err == nil {
				t.Fatal("unverified rollback ownership was accepted")
			}
			actual, err := os.ReadFile(filepath.Join(d.composeDirectory, "compose.override.yaml"))
			if err != nil || !bytes.Equal(actual, composeDocumentFixture("homelab", composeNewDigest)) || !engine.created || !engine.renamed || engine.deleted {
				t.Fatal("uncertain recovery changed the current deployment or its pin", err)
			}
			if _, err := os.Stat(d.pending); err != nil {
				t.Fatal("uncertain recovery lost its journal", err)
			}
		})
	}
}

func TestComposeUpdaterStartupAndJournalRecoveryUseTheConfiguredProject(t *testing.T) {
	for _, scenario := range []string{"startup", "recover", "invalid journal"} {
		t.Run(scenario, func(t *testing.T) {
			project, directory, state := composeDirectoryFixture(t), privateDirectory(t), privateDirectory(t)
			socket := filepath.Join(privateDirectory(t), "engine.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			old := composeContainerFixture(t, project)
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, "/v1.57")
				switch {
				case path == "/version":
					_, _ = w.Write([]byte(`{"ApiVersion":"1.57"}`))
				case scenario == "invalid journal":
					t.Error("invalid recovery intent reached a Docker mutation or container lookup", path)
					w.WriteHeader(500)
				case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/piped-update-check-"):
					w.WriteHeader(404)
				case path == "/containers/piped/json" || path == "/containers/"+oldContainerID+"/json":
					_, _ = w.Write([]byte(encodeFixture(t, old)))
				case path == "/containers/piped/archive":
					_, _ = w.Write([]byte(archiveMetadata(t, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})))
				default:
					t.Error("unexpected updater startup operation", r.Method, path)
					w.WriteHeader(500)
				}
			})}
			go func() { _ = server.Serve(listener) }()
			defer server.Close()
			journal := filepath.Join(state, "update.json")
			if scenario != "startup" {
				change := &composeChange{Project: "homelab", Service: "piped", Rollback: composeDocumentFixture("homelab", composeOldDigest)}
				if scenario == "invalid journal" {
					change.Project = "../other"
				}
				data, err := json.Marshal(dockerJournal{Old: oldContainerID, Nonce: strings.Repeat("1", 32), Compose: change})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(journal, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- DockerUpdater(ctx, DockerOptions{Container: "piped", Directory: directory, StateDirectory: state, Socket: socket, ComposeDirectory: project})
			}()
			if scenario == "invalid journal" {
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("invalid journal was accepted at startup")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("invalid recovery did not fail promptly")
				}
				return
			}
			probe := NewClient(directory, "development").client
			bounded, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			if err := waitReady(bounded, func() bool {
				response, err := probe.Get("http://updater/unknown")
				if err != nil {
					return false
				}
				defer response.Body.Close()
				return response.StatusCode == 404
			}); err != nil {
				t.Fatal("Compose updater did not start", err)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if scenario == "recover" {
				pin, err := os.ReadFile(filepath.Join(project, "compose.override.yaml"))
				if err != nil || !bytes.Equal(pin, composeDocumentFixture("homelab", composeOldDigest)) {
					t.Fatal("startup did not restore the previous desired image", err)
				}
				if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("completed startup recovery retained an uncommitted journal", err)
				}
			}
		})
	}
	if err := DockerUpdater(context.Background(), DockerOptions{Container: "piped", Directory: privateDirectory(t), StateDirectory: privateDirectory(t), Socket: "/tmp/missing-compose-engine.sock", ComposeDirectory: "relative/project"}); err == nil {
		t.Fatal("unsafe project path reached startup")
	}
}
