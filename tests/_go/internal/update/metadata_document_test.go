package update

import (
	"archive/tar"
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestDockerVersionMetadataRequiresOneCompleteJSONDocument(t *testing.T) {
	const version = "v1.0.1"
	for _, scenario := range []string{"valid", "second object", "trailing null", "trailing text", "truncated tar member"} {
		t.Run(scenario, func(t *testing.T) {
			payload := `{"version":"v1.0.1","schema":"` + strings.Repeat("a", 64) + `"}`
			switch scenario {
			case "valid":
				payload += "\n"
			case "second object":
				payload += "\n{}"
			case "trailing null":
				payload += "\nnull"
			case "trailing text":
				payload += "unexpected trailing bytes"
			}
			var buffer bytes.Buffer
			archive := tar.NewWriter(&buffer)
			size := int64(len(payload))
			if scenario == "truncated tar member" {
				size += 100
			}
			if err := archive.WriteHeader(&tar.Header{Name: ".piped-version.json", Size: size, Typeflag: tar.TypeReg, Mode: 0444}); err != nil {
				t.Fatal(err)
			}
			if _, err := archive.Write([]byte(payload)); err != nil {
				t.Fatal(err)
			}
			if scenario != "truncated tar member" {
				if err := archive.Close(); err != nil {
					t.Fatal(err)
				}
			}
			docker := dockerFixture(t, func(*http.Request) (int, string) { return http.StatusOK, buffer.String() })
			metadata, err := docker.metadataFor(context.Background(), oldContainerID)
			if scenario == "valid" {
				if err != nil || metadata.Version != version || metadata.Schema != strings.Repeat("a", 64) {
					t.Fatal("complete metadata control failed", metadata, err)
				}
			} else if err == nil {
				t.Fatal("incomplete or multi-document metadata was accepted", scenario)
			}
		})
	}
}
