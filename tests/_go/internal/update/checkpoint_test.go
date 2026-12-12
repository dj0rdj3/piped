package update

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"piped/internal/recovery"
)

func TestCheckpointMaintenanceRepliesRequireExactTransitionAndOperation(t *testing.T) {
	source := Metadata{Version: "v1.0.0", Schema: strings.Repeat("a", 64)}
	target := Metadata{Version: "v1.0.1", Schema: strings.Repeat("b", 64)}
	const operation = "7777777777777777777777777777777777777777777777777777777777777777"
	original := recovery.UpgradeStatus{ID: operation, Phase: "ready", Source: source.Version, Target: target.Version, SourceSchema: source.Schema, TargetSchema: target.Schema}
	for _, scenario := range []string{"valid", "unbound verified operation", "missing unbound", "missing bound", "wrong source", "wrong target", "wrong source schema", "wrong target schema", "wrong operation", "malformed operation", "short operation", "prior committed", "prior rolled back", "prior active", "bound prior committed", "invalid JSON", "null", "unknown field", "trailing data"} {
		t.Run(scenario, func(t *testing.T) {
			status := original
			bound := operation
			valid := false
			expected := original
			switch scenario {
			case "valid":
				valid = true
			case "unbound verified operation":
				bound, valid = "", true
			case "missing unbound":
				status, expected, bound, valid = recovery.UpgradeStatus{}, recovery.UpgradeStatus{}, "", true
			case "missing bound":
				status = recovery.UpgradeStatus{}
			case "wrong source":
				status.Source = "v0.9.0"
			case "wrong target":
				status.Target = "v1.1.0"
			case "wrong source schema":
				status.SourceSchema = strings.Repeat("c", 64)
			case "wrong target schema":
				status.TargetSchema = strings.Repeat("c", 64)
			case "wrong operation":
				status.ID = strings.Repeat("8", 64)
			case "malformed operation":
				status.ID, bound = "invalid", ""
			case "short operation":
				status.ID, bound = "77", ""
			case "prior committed", "prior rolled back", "prior active", "bound prior committed":
				status.Source, status.Target, status.Phase = "v0.9.0", source.Version, "committed"
				if scenario == "prior rolled back" {
					status.Phase = "rolled_back"
				} else if scenario == "prior active" {
					status.Phase = "ready"
				}
				if scenario != "bound prior committed" {
					bound = ""
				}
				valid = scenario == "prior committed" || scenario == "prior rolled back"
				expected = recovery.UpgradeStatus{}
			}
			data, err := json.Marshal(status)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "invalid JSON":
				data = []byte(`{"id":`)
			case "null":
				data = []byte(`null`)
			case "unknown field":
				data = []byte(`{"unknown":true}`)
			case "trailing data":
				data = append(data, []byte(` {}`)...)
			}
			actual, err := decodeUpgradeStatus(data, source, target, bound)
			if (err == nil) != valid || valid && !reflect.DeepEqual(actual, expected) {
				t.Fatal("checkpoint reply escaped its release or operation binding", scenario, actual, err)
			}
		})
	}
}
