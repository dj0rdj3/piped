package update

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"piped/internal/recovery"
)

// Both deployment adapters bind maintenance replies to the same verified
// release transition and operation before they can commit or restore anything.
func decodeUpgradeStatus(data []byte, source, target Metadata, operation string) (recovery.UpgradeStatus, error) {
	var status recovery.UpgradeStatus
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return status, errors.New("update checkpoint maintenance status must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&status); err != nil || decoder.Decode(new(any)) != io.EOF {
		return status, errors.New("invalid update checkpoint maintenance status")
	}
	if status.ID == "" {
		if operation != "" {
			return status, errors.New("update checkpoint disappeared")
		}
		return status, nil
	}
	if status.Source != source.Version || status.Target != target.Version || status.SourceSchema != source.Schema || status.TargetSchema != target.Schema {
		if operation == "" && (status.Phase == "committed" || status.Phase == "rolled_back") {
			return recovery.UpgradeStatus{}, nil // A completed earlier transition.
		}
		return status, errors.New("update checkpoint belongs to another release transition")
	}
	decoded, err := hex.DecodeString(status.ID)
	if err != nil || len(decoded) != 32 || operation != "" && operation != status.ID {
		return status, errors.New("update checkpoint belongs to another operation")
	}
	return status, nil
}
