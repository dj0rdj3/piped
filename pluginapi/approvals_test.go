package pluginapi

import (
	"strings"
	"testing"
)

func TestApprovals(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, input := range []string{"", "fixture@" + digest, " fixture@" + digest + " , other@" + digest + " "} {
		if _, err := ParseApprovals(input); err != nil {
			t.Fatal(err)
		}
	}
	for _, input := range []string{"fixture", "../bad@" + digest, "fixture@" + strings.Repeat("A", 64), "fixture@bad", "fixture@" + digest + ",fixture@" + digest} {
		if _, err := ParseApprovals(input); err == nil {
			t.Fatalf("invalid approval accepted: %q", input)
		}
	}
}
