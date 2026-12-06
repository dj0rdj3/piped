package integration

import (
	"encoding/json"
	"maps"
	"net"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"piped/internal/store"
)

// Exercise one administrator workflow across the public API, with real storage,
// encryption, admission and referential checks. No live deployment data is used.
func TestFeatureJourneyCredentialTargetsCopyAdmissionAndRevocation(t *testing.T) {
	h := newHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	key, token := h.createPersonalKey(t, cookie,
		store.ScopeCredentialsRead, store.ScopeCredentialsWrite,
		store.ScopeHostsRead, store.ScopeHostsWrite,
		store.ScopeJobsRead, store.ScopeJobsWrite,
		store.ScopeRunsRead, store.ScopeRunsWrite,
		store.ScopeNotificationsRead, store.ScopeNotificationsWrite)
	const privateValue = "feature-journey-private-value"
	call := func(method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := h.bearerRequest(method, "/api/v1"+path, token, body, nil)
		expect(t, response, status)
		if strings.Contains(response.Body.String(), privateValue) || strings.Contains(response.Body.String(), "encrypted_") {
			t.Fatal("a public response disclosed private material")
		}
		return response
	}
	created := call("POST", "/credentials", map[string]any{"mode": "generate", "name": "Workflow key"}, 201)
	var credential struct {
		Credential store.Credential `json:"credential"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &credential); err != nil {
		t.Fatal(err)
	}
	if credential.Credential.PublicKey == "" || credential.Credential.Fingerprint == "" {
		t.Fatal("generated key has no public identity")
	}

	// Own the endpoint and close handshakes immediately: this test checks target
	// snapshots and admission identity without contacting any existing SSH host.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			_ = connection.Close()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	var hosts []store.Host
	for _, name := range []string{"Zeta explicit", "Alpha tagged", "Beta excluded"} {
		created = call("POST", "/hosts", map[string]any{
			"name": name, "address": "127.0.0.1", "port": port, "username": "deploy",
			"credential_id": credential.Credential.ID, "tags": []string{"production"},
		}, 201)
		hosts = append(hosts, responseHost(t, created))
	}
	call("DELETE", "/credentials/"+credential.Credential.ID, map[string]any{}, 409)
	created = call("POST", "/notifications", map[string]any{
		"type": "webhook", "name": "Disabled workflow webhook", "method": "POST",
		"content_type": "text/plain", "body": "$status", "enabled": false,
		"endpoint": map[string]any{"url": "https://example.invalid/workflow"},
	}, 201)
	var notification struct {
		Target store.NotificationTarget `json:"target"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &notification); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{
		"name": "Production check", "script": "printf '%s' \"$TOKEN\"", "execution_mode": "sequential",
		"host_ids": []string{hosts[0].ID}, "host_tags": []string{"production"}, "excluded_host_ids": []string{hosts[2].ID},
		"notification_target_ids": []string{notification.Target.ID},
		"secrets":                 []map[string]string{{"name": "TOKEN", "value": privateValue}},
		"schedule":                map[string]any{"enabled": false, "cron": "0 2 * * *"},
	}
	job := responseJob(t, call("POST", "/jobs", input, 201))
	input["name"] = "Copied production check"
	input["copy_from"] = map[string]any{"id": job.ID, "version": job.Version}
	delete(input, "secrets")
	copy := responseJob(t, call("POST", "/jobs", input, 201))
	if copy.ID == job.ID || copy.Schedule.Enabled || !reflect.DeepEqual(copy.SecretNames, []string{"TOKEN"}) || !reflect.DeepEqual(copy.NotificationTargetIDs, []string{notification.Target.ID}) {
		t.Fatal("copied job lost reviewed secrets, notifications or paused scheduling")
	}
	staleCopy := maps.Clone(input)
	staleCopy["name"] = "Conflicting copy"
	staleCopy["copy_from"] = map[string]any{"id": job.ID, "version": job.Version + 1}
	call("POST", "/jobs", staleCopy, 409)
	call("DELETE", "/hosts/"+hosts[0].ID, map[string]any{"version": hosts[0].Version + 1}, 409)
	call("DELETE", "/notifications/"+notification.Target.ID, map[string]any{"version": notification.Target.Version}, 409)

	request := map[string]any{"version": copy.Version, "request_id": "reviewed-feature-start"}
	first := call("POST", "/jobs/"+copy.ID+"/run", request, 201)
	var admitted struct {
		Run store.Run `json:"run"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &admitted); err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, host := range admitted.Run.Hosts {
		targets = append(targets, host.HostID)
	}
	if !reflect.DeepEqual(targets, []string{hosts[0].ID, hosts[1].ID}) {
		t.Fatalf("explicit order, tag deduplication or exclusion failed: %v", targets)
	}
	second := call("POST", "/jobs/"+copy.ID+"/run", request, 201)
	var replay struct {
		Run store.Run `json:"run"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &replay); err != nil {
		t.Fatal(err)
	}
	if replay.Run.ID != admitted.Run.ID || !containsRunCount(t, call("GET", "/jobs/"+copy.ID+"/runs", nil, 200), 1) {
		t.Fatal("retry created another execution")
	}
	request["version"] = copy.Version + 1
	call("POST", "/jobs/"+copy.ID+"/run", request, 409)
	call("DELETE", "/jobs/"+job.ID, map[string]any{"version": job.Version}, 204)
	call("DELETE", "/hosts/"+hosts[0].ID, map[string]any{"version": hosts[0].Version}, 204)
	call("DELETE", "/jobs/"+copy.ID, map[string]any{"version": copy.Version}, 409)
	call("DELETE", "/jobs/"+copy.ID, map[string]any{"version": copy.Version + 1}, 204)
	for _, host := range hosts[1:] {
		call("DELETE", "/hosts/"+host.ID, map[string]any{"version": host.Version}, 204)
	}
	call("DELETE", "/credentials/"+credential.Credential.ID, map[string]any{}, 204)
	call("DELETE", "/notifications/"+notification.Target.ID, map[string]any{"version": notification.Target.Version}, 204)
	expect(t, h.request("DELETE", "/api/api-keys/"+key.ID, map[string]any{"current_password": testPassword}, cookie), 204)
	call("GET", "/jobs", nil, 401)
}
