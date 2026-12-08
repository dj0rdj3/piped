package model

import (
	"encoding/json"
	"testing"
)

func TestAdmissionPublicViewNeverRequiresPrivateSnapshot(t *testing.T) {
	for _, admission := range []Admission{CreatedRun{Run: Run{ID: "new"}}, ExistingRun{Run: Run{ID: "existing"}}} {
		if admission.PublicRun().ID == "" {
			t.Fatal("public history lost")
		}
	}
}

func TestPrivateConnectionCannotCrossJSONBoundary(t *testing.T) {
	value := Connection{Password: []byte("private credential"), SudoPassword: []byte("private sudo credential")}
	if data, err := json.Marshal(value); err == nil || len(data) != 0 {
		t.Fatal("private execution snapshot serialized")
	}
}
