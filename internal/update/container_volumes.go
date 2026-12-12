package update

import (
	"encoding/json"
	"errors"
	"strings"
)

// Container Config.Volumes declares destinations, not the allocated anonymous
// volume names. Freeze the inspect result so recreating either application or
// companion cannot silently allocate empty storage at the same destination.
func preserveContainerVolumes(info containerInfo, host map[string]json.RawMessage) error {
	volumes := []containerMount{}
	for _, mount := range info.Mounts {
		if mount.Type == "volume" {
			if mount.Name == "" || mount.Destination == "" {
				return errors.New("container volume has no persistent identity")
			}
			volumes = append(volumes, mount)
		}
	}
	if len(volumes) == 0 {
		return nil
	}
	var binds []string
	if raw := host["Binds"]; raw != nil {
		if err := json.Unmarshal(raw, &binds); err != nil {
			return err
		}
	}
	var mounts []map[string]json.RawMessage
	if raw := host["Mounts"]; raw != nil {
		if err := json.Unmarshal(raw, &mounts); err != nil {
			return err
		}
	}
	for _, volume := range volumes {
		found := false
		for index, binding := range binds {
			parts := strings.Split(binding, ":")
			if parts[0] == volume.Destination {
				binds[index] = volume.Name + ":" + binding
				found = true
			} else if len(parts) > 1 && parts[1] == volume.Destination {
				parts[0] = volume.Name
				binds[index] = strings.Join(parts, ":")
				found = true
			}
		}
		for _, mount := range mounts {
			var destination string
			if err := json.Unmarshal(mount["Target"], &destination); err != nil {
				return err
			}
			if destination == volume.Destination {
				mount["Source"], _ = json.Marshal(volume.Name)
				found = true
			}
		}
		if !found {
			name, _ := json.Marshal(volume.Name)
			destination, _ := json.Marshal(volume.Destination)
			readOnly, _ := json.Marshal(!volume.RW)
			mounts = append(mounts, map[string]json.RawMessage{
				"Type":          json.RawMessage(`"volume"`),
				"Source":        name,
				"Target":        destination,
				"ReadOnly":      readOnly,
				"VolumeOptions": json.RawMessage(`{"NoCopy":true}`),
			})
		}
	}
	// Only fixed scalar slices and validated RawMessages are serialized here.
	if len(binds) > 0 {
		host["Binds"], _ = json.Marshal(binds)
	}
	if len(mounts) > 0 {
		host["Mounts"], _ = json.Marshal(mounts)
	}
	return nil
}
