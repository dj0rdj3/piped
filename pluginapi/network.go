package pluginapi

import "encoding/json"

// DNSResult reports whether a name resolves from the Piped server. Status is
// resolved, missing (no address record), or unavailable (lookup failed).
type DNSResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

func LookupHosts(names []string) ([]DNSResult, error) {
	var result []DNSResult
	err := Call("dns.lookup", struct {
		Names []string `json:"names"`
	}{names}, &result)
	return result, err
}

// GetMany performs bounded concurrent GETs through one declared connection.
// Root selects nested JSON objects; fields selects exact keys from that object.
// Only selected fields reach the guest. An unavailable request has a fixed Error.
func GetMany(connection string, paths, root, fields []string) ([]HTTPResponse, error) {
	var result []HTTPResponse
	err := Call("http.batch", struct {
		Connection string   `json:"connection"`
		Paths      []string `json:"paths"`
		Root       []string `json:"root"`
		Fields     []string `json:"fields"`
	}{connection, paths, root, fields}, &result)
	return result, err
}

// SelectedObject is the filtered JSON object returned by a batched GET.
type SelectedObject = map[string]json.RawMessage
