package pluginapi

// HTTPResponse contains a bounded response body and an opaque origin identity.
// The host supplies encrypted connection settings; the guest never supplies a URL,
// arbitrary headers, a method, or a body. Requests are read-only HTTPS GETs.
type HTTPResponse struct {
	Selected SelectedObject `json:"selected,omitempty"`
	Error    string         `json:"error,omitempty"`
	Body     []byte         `json:"body"`
	Source   string         `json:"source"`
}

func Get(connection, path string) (HTTPResponse, error) {
	var response HTTPResponse
	err := Call("http.request", struct {
		Connection string `json:"connection"`
		Path       string `json:"path"`
	}{connection, path}, &response)
	return response, err
}

type Schedule struct {
	Action          string `json:"action"`
	IntervalMinutes int    `json:"interval_minutes"`
	Enabled         bool   `json:"enabled"`
	Version         int64  `json:"version"`
	NextRun         int64  `json:"next_run"`
}

func GetSchedule() (Schedule, error) {
	var value Schedule
	err := Call("schedule.get", struct{}{}, &value)
	return value, err
}

// SetSchedule persists one non-overlapping action schedule, pinned to this exact
// approved archive and the enabling caller's scopes. Updates need its version.
func SetSchedule(value Schedule) (Schedule, error) {
	var result Schedule
	err := Call("schedule.set", value, &result)
	return result, err
}

type Host struct {
	ID           string   `json:"id,omitempty"`
	Name         string   `json:"name"`
	Address      string   `json:"address"`
	Port         int      `json:"port"`
	Username     string   `json:"username"`
	CredentialID string   `json:"credential_id"`
	RunAsSudo    bool     `json:"run_as_sudo"`
	Tags         []string `json:"tags"`
	Version      int64    `json:"version,omitempty"`
}

type ImportedHost struct {
	RemoteID string `json:"remote_id"`
	Host     Host   `json:"host"`
}

type HostCandidate struct {
	RemoteID string `json:"remote_id"`
	Name     string `json:"name"`
}

// MatchHosts checks existing ownership and occupied names in one read-only snapshot.
// Results follow candidate order. It requires hosts:read and never adopts a host.
func MatchHosts(source string, candidates []HostCandidate) ([]bool, error) {
	var matches []bool
	err := Call("hosts.match", struct {
		Source     string          `json:"source"`
		Candidates []HostCandidate `json:"candidates"`
	}{source, candidates}, &matches)
	return matches, err
}

type SyncResult struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Deleted int `json:"deleted"`
}

// ReconcileHosts atomically saves an inventory and deletes missing owned hosts.
// Present must include filtered-out records. Manual hosts are never adopted.
// Set createOnly to preserve existing hosts and skip names already in use.
func ReconcileHosts(source string, hosts []ImportedHost, present []string, createOnly bool) (SyncResult, error) {
	var result SyncResult
	err := Call("hosts.reconcile", struct {
		Source     string         `json:"source"`
		Hosts      []ImportedHost `json:"hosts"`
		Present    []string       `json:"present"`
		CreateOnly bool           `json:"create_only"`
	}{source, hosts, present, createOnly}, &result)
	return result, err
}
