package update

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerPreparationPreservesAJournalThatAppearsDuringInspection(t *testing.T) {
	old := containerFixture(t, oldContainerID, "piped", "", true)
	const contents = "recovery intent created after the initial admission check"
	var target *dockerDeployment
	inspected := false
	var unexpected []string
	target = dockerFixture(t, func(request *http.Request) (int, string) {
		if request.Method == http.MethodGet && request.URL.Path == "/v1.57/containers/piped/json" {
			inspected = true
			if err := os.WriteFile(target.pending, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			return http.StatusOK, encodeFixture(t, old)
		}
		unexpected = append(unexpected, request.Method+" "+request.URL.Path)
		return http.StatusInternalServerError, "unexpected deployment operation"
	})
	ctx := preparedFixtureContext(t, context.Background(), target, "v1.0.1")
	err := target.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})
	data, readErr := os.ReadFile(target.pending)
	if !inspected || !errors.Is(err, os.ErrExist) || len(unexpected) != 0 || readErr != nil || string(data) != contents {
		t.Fatalf("late journal collision changed recovery or deployment state: inspected=%v prepare=%v extra=%v read=%v preserved=%v", inspected, err, unexpected, readErr, string(data) == contents)
	}
}

func TestNativePreparationPreservesAJournalThatAppearsDuringPreflight(t *testing.T) {
	target := nativeFixture(t)
	before, err := os.ReadFile(target.binary)
	if err != nil {
		t.Fatal(err)
	}
	stageFixture(t, target, "v1.0.1", strings.Repeat("a", 64))
	const contents = "recovery intent discovered after initial native admission"
	preflight := target.checkpointRunner
	reached := false
	target.checkpointRunner = func(ctx context.Context, binary string, arguments ...string) ([]byte, error) {
		if len(arguments) == 2 && arguments[0] == "--action" && arguments[1] == "preflight" {
			reached = true
			if err := os.WriteFile(target.pending, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return preflight(ctx, binary, arguments...)
	}
	ctx := preparedFixtureContext(t, context.Background(), target, "v1.0.1")
	err = target.Prepare(ctx, Release{Version: "v1.0.1"}, Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)})
	journal, journalErr := os.ReadFile(target.pending)
	current, currentErr := os.ReadFile(target.binary)
	previous, previousErr := os.ReadFile(target.previous)
	_, stageErr := os.Lstat(target.staged)
	if !reached || !errors.Is(err, os.ErrExist) || journalErr != nil || string(journal) != contents || currentErr != nil || previousErr != nil || !bytes.Equal(current, before) || !bytes.Equal(previous, before) || !errors.Is(stageErr, os.ErrNotExist) || target.preparation != nil {
		t.Fatal("late native journal collision changed recovery material or retained active preparation", reached, err, journalErr, currentErr, previousErr, stageErr)
	}
}

func TestOfficialPluginPublicationPreservesADestinationThatAppearsDuringDownload(t *testing.T) {
	directory := privateDirectory(t)
	path := filepath.Join(directory, officialSnapshotName("v1.0.1"))
	const contents = "directory created after the candidate path was inspected"
	bundle := officialBundle(t, map[string][]byte{"fixture": officialArchive(t, "fixture", "1.0.0")})
	client := officialHTTP(t, bundle, bundle)
	original := client.Transport
	downloaded := false
	client.Transport = transportFunc(func(request *http.Request) (*http.Response, error) {
		if strings.Contains(request.URL.Path, "/v1.0.1/") && strings.HasSuffix(request.URL.Path, "/piped-plugins.tar.gz") {
			downloaded = true
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "keep"), []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return original.RoundTrip(request)
	})
	ctx := fixtureProofContext(context.Background(), client, "v1.0.0", "v1.0.1")
	err := prepareOfficialPlugins(ctx, client, directory, "v1.0.0", "v1.0.1")
	var publicationErr *os.LinkError
	data, readErr := os.ReadFile(filepath.Join(path, "keep"))
	if !downloaded || !errors.As(err, &publicationErr) || publicationErr.Op != "rename" || readErr != nil || string(data) != contents {
		t.Fatal("late snapshot destination was replaced or did not reach atomic publication", downloaded, err, readErr)
	}
}
