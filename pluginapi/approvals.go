// Package approval configuration is shared by the host's configuration reader.
package pluginapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
)

var approvalID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

// Approvals pin the entire archive, including executable code, capability grants
// and custom UI. A changed package must be reviewed and approved again.
func ParseApprovals(value string) (map[string]string, error) {
	approved := map[string]string{}
	if strings.TrimSpace(value) == "" {
		return approved, nil
	}
	for _, entry := range strings.Split(value, ",") {
		id, digest, ok := strings.Cut(strings.TrimSpace(entry), "@")
		decoded, err := hex.DecodeString(digest)
		if !ok || !approvalID.MatchString(id) || err != nil || len(decoded) != sha256.Size || digest != strings.ToLower(digest) || approved[id] != "" || len(approved) >= 8 {
			return nil, errors.New("PIPED_PLUGIN_APPROVALS must contain at most eight unique id@sha256 entries")
		}
		approved[id] = digest
	}
	return approved, nil
}
