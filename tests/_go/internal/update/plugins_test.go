package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piped/internal/plugins"
)

func officialArchive(t *testing.T, id, version string) []byte {
	t.Helper()
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	file, err := archive.Create("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest := plugins.Manifest{API: 1, ID: id, Name: "Official fixture", Version: version,
		Views: []plugins.View{{ID: "main", Title: "Fixture", Components: []plugins.Component{{ID: "text", Type: "text", Label: "Version", Text: version}}}}}
	if err := json.NewEncoder(file).Encode(manifest); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Inspect(data.Bytes()); err != nil {
		t.Fatal("invalid official archive fixture", err)
	}
	return data.Bytes()
}

func officialBundle(t *testing.T, packages map[string][]byte) []byte {
	t.Helper()
	files := map[string][]byte{}
	var approvals, checksums strings.Builder
	for id, data := range packages {
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		files[id+".piped-plugin"] = data
		fmt.Fprintf(&approvals, "%s@%s\n", id, digest)
		fmt.Fprintf(&checksums, "%s  ./%s.piped-plugin\n", digest, id)
	}
	files["APPROVALS"], files["SHA256SUMS"] = []byte(approvals.String()), []byte(checksums.String())
	return bundleFiles(t, files)
}

func bundleFiles(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var data bytes.Buffer
	compressed := gzip.NewWriter(&data)
	archive := tar.NewWriter(compressed)
	if err := archive.WriteHeader(&tar.Header{Name: "piped-plugins/", Typeflag: tar.TypeDir, Mode: 0700}); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		if err := archive.WriteHeader(&tar.Header{Name: "piped-plugins/" + name, Typeflag: tar.TypeReg, Size: int64(len(data)), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func officialHTTP(t *testing.T, current, candidate []byte) *http.Client {
	t.Helper()
	client := fixtureHTTP(t, func(r *http.Request) (int, string) {
		data := candidate
		if strings.Contains(r.URL.Path, "/v1.0.0/") || strings.Contains(r.URL.Path, "/v1.0.0-update-test.1/") {
			data = current
		}
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
			return 200, fmt.Sprintf("%x  piped-plugins.tar.gz\n", sha256.Sum256(data))
		}
		if !strings.HasSuffix(r.URL.Path, "/piped-plugins.tar.gz") {
			t.Errorf("unexpected official plugin request: %s", r.URL.Path)
			return 404, "unexpected request"
		}
		return 200, string(data)
	})
	registerAssetFixtures(t, client, func(version string) map[string][]byte {
		data := candidate
		if version == "v1.0.0" || version == "v1.0.0-update-test.1" {
			data = current
		}
		return map[string][]byte{"piped-plugins.tar.gz": data}
	})
	return client
}

func newTestAgent(t *testing.T, target deployment) *Agent {
	t.Helper()
	agent := newAgent(target, privateDirectory(t))
	bundle := officialBundle(t, map[string][]byte{"fixture": officialArchive(t, "fixture", "1.0.0")})
	agent.download = officialHTTP(t, bundle, bundle)
	signAgentFixtures(t, agent, "v1.0.0", "v1.0.1")
	return agent
}

func TestOfficialSnapshotsFollowVersionAndKeepOriginalApprovalAcrossUpdates(t *testing.T) {
	directory := privateDirectory(t)
	first := officialArchive(t, "fixture", "1.0.0")
	second := officialArchive(t, "fixture", "1.1.0")
	third := officialArchive(t, "fixture", "1.2.0")
	client := officialHTTP(t, officialBundle(t, map[string][]byte{"fixture": first}), officialBundle(t, map[string][]byte{"fixture": second, "new-plugin": officialArchive(t, "new-plugin", "1.0.0")}))
	if err := prepareOfficialPlugins(fixtureProofContext(context.Background(), client, "v1.0.0", "v1.0.1"), client, directory, "v1.0.0", "v1.0.1"); err != nil {
		t.Fatal(err)
	}
	old, err := OfficialPluginUpdates(directory, "v1.0.0")
	if err != nil || len(old) != 0 {
		t.Fatal("preparation changed the running release", old, err)
	}
	origin := fmt.Sprintf("%x", sha256.Sum256(first))
	selected, err := OfficialPluginUpdates(directory, "v1.0.1")
	if err != nil || !bytes.Equal(selected[origin], second) || len(selected) != 1 {
		t.Fatal("matching release did not select its official plugin", err)
	}
	client = officialHTTP(t, nil, officialBundle(t, map[string][]byte{"fixture": third}))
	if err := prepareOfficialPlugins(fixtureProofContext(context.Background(), client, "v1.0.1", "v1.0.2"), client, directory, "v1.0.1", "v1.0.2"); err != nil {
		t.Fatal(err)
	}
	selected, err = OfficialPluginUpdates(directory, "v1.0.2")
	if err != nil || !bytes.Equal(selected[origin], third) || len(selected) != 2 {
		t.Fatal("subsequent update lost the original approved archive", selected, err)
	}
	rolledBack, err := OfficialPluginUpdates(directory, "v1.0.1")
	if err != nil || !bytes.Equal(rolledBack[origin], second) {
		t.Fatal("rollback did not recover its plugin version", err)
	}
	if disabled, err := OfficialPluginUpdates("/not/a/real/directory", "development"); err != nil || len(disabled) != 0 {
		t.Fatal("source builds tried to load release plugins", err)
	}
	if missing, err := OfficialPluginUpdates(filepath.Join(directory, "absent"), "v1.0.1"); err != nil || len(missing) != 0 {
		t.Fatal("missing cache broke an unmanaged installation", err)
	}
}

func TestOfficialPluginDownloadFailureCannotStopOrPrepareRunningServer(t *testing.T) {
	fixture := &deploymentFixture{}
	agent := newTestAgent(t, fixture)
	agent.download = fixtureHTTP(t, func(*http.Request) (int, string) { return 200, "invalid checksums" })
	agent.apply(context.Background(), Release{Version: "v1.0.1"})
	if status := agent.snapshot(); status.Phase != "failed" || len(fixture.calls) != 1 || fixture.calls[0] != "current" {
		t.Fatal("unverified plugin bundle disturbed the server", status, fixture.calls)
	}
}

func TestOfficialSnapshotRejectsUnsafeFilesAndCorruptApprovalRecords(t *testing.T) {
	valid := officialPlugins{Version: "v1.0.1", Packages: map[string][]byte{"fixture": officialArchive(t, "fixture", "1.1.0")}, Origins: map[string]string{strings.Repeat("a", 64): "fixture"}}
	for _, scenario := range []string{"symlink", "directory", "public", "invalid JSON", "trailing JSON", "unknown field", "wrong version", "empty packages", "invalid package", "wrong ID", "invalid digest", "unknown origin"} {
		t.Run(scenario, func(t *testing.T) {
			directory := privateDirectory(t)
			path := filepath.Join(directory, officialSnapshotName("v1.0.1"))
			data, _ := json.Marshal(valid)
			switch scenario {
			case "symlink":
				if err := os.Symlink("missing", path); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "invalid JSON":
				data = []byte("invalid")
			case "trailing JSON":
				data = append(data, []byte(" {}")...)
			case "unknown field":
				data = append([]byte(`{"unknown":1,`), data[1:]...)
			case "wrong version":
				data = bytes.ReplaceAll(data, []byte("v1.0.1"), []byte("v9.0.0"))
			case "empty packages":
				data = []byte(`{"version":"v1.0.1","packages":{}}`)
			case "invalid package":
				data = []byte(`{"version":"v1.0.1","packages":{"fixture":"eA=="}}`)
			case "wrong ID":
				data = bytes.ReplaceAll(data, []byte(`"fixture":`), []byte(`"different":`))
			case "invalid digest":
				data = bytes.ReplaceAll(data, []byte(strings.Repeat("a", 64)), []byte("invalid"))
			case "unknown origin":
				data = bytes.ReplaceAll(data, []byte(`:"fixture"`), []byte(`:"unknown"`))
			}
			if scenario != "symlink" && scenario != "directory" {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if scenario == "public" {
					if err := os.Chmod(path, 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := OfficialPluginUpdates(directory, "v1.0.1"); err == nil {
				t.Fatal("accepted unsafe snapshot", scenario)
			}
		})
	}
}

func TestOfficialBundleRejectsCorruptionTraversalAndMismatchedFingerprints(t *testing.T) {
	data := officialArchive(t, "fixture", "1.0.0")
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	valid := map[string][]byte{"fixture.piped-plugin": data, "APPROVALS": []byte("fixture@" + digest + "\n"), "SHA256SUMS": []byte(digest + "  ./fixture.piped-plugin\n")}
	for _, scenario := range []string{"gzip", "truncated gzip", "oversized expansion", "tar", "unexpected entry", "traversal", "nested entry", "invalid approvals", "missing approvals", "extra archive", "invalid package", "wrong ID", "wrong archive digest", "missing checksums", "invalid checksums", "unknown checksum", "duplicate checksum", "wrong checksum", "oversized metadata", "oversized archive"} {
		t.Run(scenario, func(t *testing.T) {
			files := map[string][]byte{}
			for name, data := range valid {
				files[name] = data
			}
			switch scenario {
			case "unexpected entry":
				files["unexpected"] = []byte("x")
			case "traversal":
				files["../outside.piped-plugin"] = data
			case "nested entry":
				files["nested/fixture.piped-plugin"] = data
			case "invalid approvals":
				files["APPROVALS"] = []byte("fixture@invalid")
			case "missing approvals":
				delete(files, "APPROVALS")
			case "extra archive":
				files["extra.piped-plugin"] = data
			case "invalid package":
				files["fixture.piped-plugin"] = []byte("invalid")
			case "wrong ID":
				files["fixture.piped-plugin"] = officialArchive(t, "different", "1.0.0")
			case "wrong archive digest":
				files["APPROVALS"] = []byte("fixture@" + strings.Repeat("0", 64))
			case "missing checksums":
				files["SHA256SUMS"] = nil
			case "invalid checksums":
				files["SHA256SUMS"] = []byte("invalid\n")
			case "unknown checksum":
				files["SHA256SUMS"] = []byte(digest + "  missing.piped-plugin\n")
			case "duplicate checksum":
				files["SHA256SUMS"] = append(append([]byte{}, files["SHA256SUMS"]...), files["SHA256SUMS"]...)
			case "wrong checksum":
				files["SHA256SUMS"] = []byte(strings.Repeat("0", 64) + "  fixture.piped-plugin\n")
			case "oversized metadata":
				files["APPROVALS"] = bytes.Repeat([]byte("x"), 65537)
			case "oversized archive":
				files["fixture.piped-plugin"] = make([]byte, 8*1024*1024+1)
			}
			bundle := bundleFiles(t, files)
			switch scenario {
			case "gzip":
				bundle = []byte("invalid gzip")
			case "truncated gzip":
				bundle = bundle[:len(bundle)-8]
			case "tar", "oversized expansion":
				var raw bytes.Buffer
				gz := gzip.NewWriter(&raw)
				content := []byte("not a tar archive")
				if scenario == "oversized expansion" {
					content = make([]byte, 65*1024*1024+1)
				}
				if _, err := gz.Write(content); err != nil {
					t.Fatal(err)
				}
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
				bundle = raw.Bytes()
			}
			if _, err := inspectOfficialBundle(bundle); err == nil {
				t.Fatal("unsafe bundle accepted", scenario)
			}
		})
	}
}

func TestSnapshotFailuresLeaveTheRunningReleaseSelected(t *testing.T) {
	first := officialArchive(t, "fixture", "1.0.0")
	second := officialArchive(t, "fixture", "2.0.0")
	oldBundle, newBundle := officialBundle(t, map[string][]byte{"fixture": first}), officialBundle(t, map[string][]byte{"fixture": second})
	for _, scenario := range []string{"invalid current snapshot", "current offline", "candidate offline", "occupied stage", "stage create", "rename"} {
		t.Run(scenario, func(t *testing.T) {
			directory := privateDirectory(t)
			path := filepath.Join(directory, officialSnapshotName("v1.0.1"))
			client := officialHTTP(t, oldBundle, newBundle)
			switch scenario {
			case "invalid current snapshot":
				if err := os.WriteFile(filepath.Join(directory, officialSnapshotName("v1.0.0")), []byte("bad JSON"), 0600); err != nil {
					t.Fatal(err)
				}
			case "current offline":
				client = fixtureHTTP(t, func(*http.Request) (int, string) { return 503, "offline" })
			case "candidate offline":
				original := client.Transport
				client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
					if strings.Contains(r.URL.Path, "/v1.0.1/") {
						return &http.Response{StatusCode: 503, Body: http.NoBody, Header: make(http.Header)}, nil
					}
					return original.RoundTrip(r)
				})
			case "occupied stage":
				if err := os.Mkdir(path+".next", 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path+".next", "keep"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "stage create":
				if err := os.Symlink("/dev/null", path+".next"); err != nil {
					t.Fatal(err)
				}
			case "rename":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			err := prepareOfficialPlugins(fixtureProofContext(context.Background(), client, "v1.0.0", "v1.0.1"), client, directory, "v1.0.0", "v1.0.1")
			if scenario == "stage create" {
				if err != nil {
					t.Fatal("stale stage symlink was not safely replaced", err)
				}
				info, err := os.Lstat(path)
				if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
					t.Fatal(info, err)
				}
			} else if err == nil {
				t.Fatal("failed snapshot preparation succeeded", scenario)
			}
		})
	}
}

func TestOfficialSnapshotApprovalHistoryIsBoundedAndPrivate(t *testing.T) {
	directory := privateDirectory(t)
	data := officialArchive(t, "fixture", "1.0.0")
	snapshot := officialPlugins{Version: "v1.0.0", Packages: map[string][]byte{"fixture": data}, Origins: map[string]string{}}
	for i := 0; i < 8192; i++ {
		snapshot.Origins[fmt.Sprintf("%064x", i)] = "fixture"
	}
	encoded, _ := json.Marshal(snapshot)
	path := filepath.Join(directory, officialSnapshotName("v1.0.0"))
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	bundle := officialBundle(t, snapshot.Packages)
	client := officialHTTP(t, bundle, bundle)
	if err := prepareOfficialPlugins(fixtureProofContext(context.Background(), client, "v1.0.0", "v1.0.1"), client, directory, "v1.0.0", "v1.0.1"); err == nil {
		t.Fatal("unbounded approval history was retained")
	}
	snapshot.Origins[fmt.Sprintf("%064x", 8192)] = "fixture"
	encoded, _ = json.Marshal(snapshot)
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OfficialPluginUpdates(directory, "v1.0.0"); err == nil {
		t.Fatal("oversized approval history loaded")
	}
	if err := os.Truncate(path, 96*1024*1024+1); err != nil {
		t.Fatal(err)
	}
	if _, err := OfficialPluginUpdates(directory, "v1.0.0"); err == nil {
		t.Fatal("oversized snapshot loaded")
	}
}

func TestOfficialBundleRejectsTruncatedEntryBody(t *testing.T) {
	var raw bytes.Buffer
	archive := tar.NewWriter(&raw)
	if err := archive.WriteHeader(&tar.Header{Name: "piped-plugins/fixture.piped-plugin", Typeflag: tar.TypeReg, Mode: 0600, Size: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	if _, err := gz.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectOfficialBundle(compressed.Bytes()); err == nil {
		t.Fatal("truncated entry was accepted")
	}
}

func TestOfficialSnapshotCleanupKeepsCurrentPreviousAndUnrelatedFiles(t *testing.T) {
	directory := privateDirectory(t)
	for _, name := range []string{officialSnapshotName("v1.0.0"), officialSnapshotName("v1.0.1"), officialSnapshotName("v1.0.2"), "unrelated.json", ".piped-plugins-v1.0.3.json.next"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("retained"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneOfficialPlugins(directory, "v1.0.1", "v1.0.2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, officialSnapshotName("v1.0.0"))); !os.IsNotExist(err) {
		t.Fatal("obsolete snapshot was retained", err)
	}
	for _, name := range []string{officialSnapshotName("v1.0.1"), officialSnapshotName("v1.0.2"), "unrelated.json", ".piped-plugins-v1.0.3.json.next"} {
		if _, err := os.Stat(filepath.Join(directory, name)); err != nil {
			t.Fatal("cleanup removed a retained file", name, err)
		}
	}
}

func installOfficialFixture(t *testing.T, directory, configuredRoot string, env []byte) ([]byte, []byte, []byte) {
	t.Helper()
	old := officialArchive(t, "fixture", "1.0.0")
	updated := officialArchive(t, "fixture", "2.0.0")
	pluginDirectory := filepath.Join(directory, "plugins")
	if err := os.MkdirAll(pluginDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDirectory, "fixture.piped-plugin"), old, 0600); err != nil {
		t.Fatal(err)
	}
	env = bytes.ReplaceAll(env, []byte("PIPED_PLUGIN_DIRECTORY=/var/lib/piped/plugins"), []byte("PIPED_PLUGIN_DIRECTORY="+configuredRoot+"/plugins"))
	env = bytes.ReplaceAll(env, []byte("PIPED_PLUGIN_DATA_DIRECTORY=/var/lib/piped/plugin-data"), []byte("PIPED_PLUGIN_DATA_DIRECTORY="+configuredRoot+"/plugin-data"))
	env = bytes.ReplaceAll(env, []byte("PIPED_PLUGIN_APPROVALS=\n"), []byte(fmt.Sprintf("PIPED_PLUGIN_APPROVALS=fixture@%x\n", sha256.Sum256(old))))
	if err := os.WriteFile(filepath.Join(directory, ".env"), env, 0600); err != nil {
		t.Fatal(err)
	}
	return env, officialBundle(t, map[string][]byte{"fixture": old}), officialBundle(t, map[string][]byte{"fixture": updated})
}

func assertFixturePlugin(t *testing.T, ctx context.Context, base, host, cookie, token, version string) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/plugins", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = host
	request.AddCookie(&http.Cookie{Name: cookie, Value: token})
	response, err := healthClient().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Plugins []plugins.Package `json:"plugins"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal("plugin catalog could not be decoded", response.StatusCode, err)
	}
	if response.StatusCode != 200 || len(result.Plugins) != 1 || result.Plugins[0].Manifest.ID != "fixture" || result.Plugins[0].Manifest.Version != version || !result.Plugins[0].Enabled {
		t.Fatal("server selected the wrong official plugin", response.StatusCode, result)
	}
}

func TestSnapshotCleanupFailureCannotUndoAHealthyInstallation(t *testing.T) {
	fixture := &deploymentFixture{}
	agent := newTestAgent(t, fixture)
	fixture.afterHealthy = func() {
		if err := os.RemoveAll(agent.directory); err != nil {
			t.Fatal(err)
		}
	}
	agent.apply(context.Background(), Release{Version: "v1.0.1"})
	if status := agent.snapshot(); status.Phase != "complete" || status.Current != "v1.0.1" {
		t.Fatal("cleanup failure undid a healthy update", status)
	}
	for _, call := range fixture.calls {
		if call == "rollback" {
			t.Fatal("successful update was rolled back for obsolete snapshot cleanup")
		}
	}
}

func TestOfficialReleaseBundleMatchesThePublishedContract(t *testing.T) {
	path := os.Getenv("PIPED_OFFICIAL_BUNDLE_TEST_PATH")
	if path == "" {
		t.Skip("set PIPED_OFFICIAL_BUNDLE_TEST_PATH to verify the built official release asset")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	packages, err := inspectOfficialBundle(data)
	if err != nil {
		t.Fatal("published official bundle cannot be updated", err)
	}
	if len(packages) != 1 || packages["proxmox"] == nil {
		t.Fatal("official release omitted the Proxmox package")
	}
}
