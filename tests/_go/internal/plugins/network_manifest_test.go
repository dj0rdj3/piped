package plugins

import (
	"encoding/json"
	"os"
	"testing"
)

func TestNetworkSectionAndWarningMetadata(t *testing.T) {
	data, err := os.ReadFile("../../bundled-plugins/proxmox/package/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "warning", "emphasis", "section", "capabilities"} {
		var manifest Manifest
		if err := json.Unmarshal(data, &manifest); err != nil {
			t.Fatal(err)
		}
		if invalid == "capabilities" {
			manifest.Capabilities = append(manifest.Capabilities, "dns:lookup")
		}
		for index := range manifest.Views[0].Components {
			component := &manifest.Views[0].Components[index]
			if invalid == "emphasis" && component.Type == "table" {
				component.Columns[0].Warning = ""
				component.Columns[0].WarningEmphasis = true
			}
			if invalid == "warning" && component.Type == "table" {
				component.Columns[0].Warning = "bad/name"
			}
			if invalid == "section" && component.Type == "form" {
				component.Fields[0].Section = "bad\nsection"
			}
		}
		err = manifest.validate()
		if invalid == "" && err != nil || invalid != "" && err == nil {
			t.Fatal("metadata validation changed", invalid, err)
		}
	}
}
