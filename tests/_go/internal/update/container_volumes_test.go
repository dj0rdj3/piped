package update

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestContainerRecreationRetainsAllocatedVolumeIdentityAcrossUpdates(t *testing.T) {
	for _, scenario := range []string{"anonymous bind", "read-only anonymous bind", "named bind", "anonymous mount", "image volume"} {
		t.Run(scenario, func(t *testing.T) {
			const identity = "original_allocated_volume_123"
			info := containerInfo{HostConfig: map[string]json.RawMessage{}, Mounts: []containerMount{{Type: "volume", Source: "/docker/volumes/original/_data", Destination: "/state", Name: identity, RW: scenario != "read-only anonymous bind"}}}
			switch scenario {
			case "anonymous bind":
				info.HostConfig["Binds"] = json.RawMessage(`["/state"]`)
			case "read-only anonymous bind":
				info.HostConfig["Binds"] = json.RawMessage(`["/state:ro"]`)
			case "named bind":
				info.HostConfig["Binds"] = json.RawMessage(`["operator_name:/state:rw,nocopy"]`)
			case "anonymous mount":
				info.HostConfig["Mounts"] = json.RawMessage(`[{"Type":"volume","Target":"/state","VolumeOptions":{"NoCopy":true}}]`)
			}
			original := encodeFixture(t, info.HostConfig)
			for update := range 3 {
				host, err := preservedHostConfig(info)
				if err != nil {
					t.Fatal(err)
				}
				if update == 0 && original != encodeFixture(t, info.HostConfig) {
					t.Fatal("volume preservation mutated the retained inspect snapshot")
				}
				if raw := host["Binds"]; raw != nil {
					var binds []string
					if err := json.Unmarshal(raw, &binds); err != nil {
						t.Fatal(err)
					}
					expected := identity + ":/state"
					if scenario == "read-only anonymous bind" {
						expected += ":ro"
					} else if scenario == "named bind" {
						expected += ":rw,nocopy"
					}
					if len(binds) != 1 || binds[0] != expected {
						t.Fatal("recreation allocated a fresh volume or changed its access options", update, binds)
					}
				} else {
					var mounts []struct {
						Type, Source, Target string
						ReadOnly             bool
						VolumeOptions        struct{ NoCopy bool }
					}
					if err := json.Unmarshal(host["Mounts"], &mounts); err != nil {
						t.Fatal(err)
					}
					if len(mounts) != 1 || mounts[0].Type != "volume" || mounts[0].Source != identity || mounts[0].Target != "/state" || mounts[0].ReadOnly || !mounts[0].VolumeOptions.NoCopy {
						t.Fatal("image-declared storage was not frozen to its existing volume", update, mounts)
					}
				}
				info.HostConfig = host
			}
		})
	}
}

func TestContainerVolumePreservationRejectsAmbiguousStorageBeforeRecreation(t *testing.T) {
	for _, scenario := range []string{"missing identity", "missing target", "invalid binds", "invalid mounts", "invalid mount target"} {
		t.Run(scenario, func(t *testing.T) {
			info := containerInfo{HostConfig: map[string]json.RawMessage{}, Mounts: []containerMount{{Type: "volume", Destination: "/state", Name: "volume"}}}
			switch scenario {
			case "missing identity":
				info.Mounts[0].Name = ""
			case "missing target":
				info.Mounts[0].Destination = ""
			case "invalid binds":
				info.HostConfig["Binds"] = json.RawMessage(`{}`)
			case "invalid mounts":
				info.HostConfig["Mounts"] = json.RawMessage(`"invalid"`)
			case "invalid mount target":
				info.HostConfig["Mounts"] = json.RawMessage(`[{"Type":"volume","Target":false}]`)
			}
			if _, err := preservedHostConfig(info); err == nil {
				t.Fatal("ambiguous volume configuration was accepted", scenario)
			}
		})
	}
	info := containerInfo{HostConfig: map[string]json.RawMessage{"Binds": json.RawMessage(`["/operator:/state:ro"]`)}, Mounts: []containerMount{{Type: "bind", Source: "/operator", Destination: "/state"}}}
	host, err := preservedHostConfig(info)
	if err != nil || !bytes.Equal(host["Binds"], info.HostConfig["Binds"]) {
		t.Fatal("ordinary bind mount options changed", host, err)
	}
}
