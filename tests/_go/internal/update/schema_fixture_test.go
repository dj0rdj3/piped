package update

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseSchemaFixturesAppendWithoutReusingPublishedVersions(t *testing.T) {
	if overrides := schemaReleaseOverrides(t, 0); len(overrides) != 0 {
		t.Fatal("unchanged release added schema overrides", overrides)
	}
	overrides := schemaReleaseOverrides(t, 3)
	if len(overrides) != 10 {
		t.Fatal("three releases must add three migrations per family and one snapshot catalog override", len(overrides))
	}
	for _, family := range []string{"sqlite", "postgres", "mysql"} {
		entries, err := os.ReadDir(filepath.Join("..", "store", "migrations", family))
		if err != nil {
			t.Fatal(err)
		}
		existing := map[int]bool{}
		for _, entry := range entries {
			var version int
			if _, err := fmt.Sscanf(entry.Name(), "%d_", &version); err != nil {
				t.Fatal(err)
			}
			existing[version] = true
		}
		previous := 0
		count := 0
		for _, override := range overrides {
			if !strings.HasPrefix(override.path, "internal/store/migrations/"+family+"/") {
				continue
			}
			var version int
			if _, err := fmt.Sscanf(filepath.Base(override.path), "%d_", &version); err != nil {
				t.Fatal(err)
			}
			if existing[version] || (count > 0 && version != previous+1) {
				t.Fatal("fixture overwrote history or skipped a version", family, version)
			}
			previous = version
			count++
		}
		if count != 3 {
			t.Fatal("fixture lost a database family", family, count)
		}
	}
}
