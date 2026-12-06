//go:build wasip1 && wasm

package pluginapi

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func resetSDKFixture(t *testing.T) {
	t.Helper()
	if err := Call("fixture.reset", nil, nil); err != nil {
		t.Fatal("could not establish the independent SDK fixture", err)
	}
}

func TestWASICallRejectsMalformedAndDeniedHostResponses(t *testing.T) {
	resetSDKFixture(t)
	const emptyRequest = `{"method":"fixture.success","input":{"padding":""}}`
	padding := strings.Repeat("x", 65536-len(emptyRequest))
	if err := Call("fixture.success", map[string]string{"padding": padding}, nil); err != nil {
		t.Fatal("exact 64 KiB request was rejected", err)
	}
	if err := Call("fixture.success", map[string]string{"padding": padding + "x"}, nil); err == nil {
		t.Fatal("request above 64 KiB was accepted")
	}
	for _, method := range []string{"fixture.zero", "fixture.oversized", "fixture.malformed", "fixture.denied", "fixture.wrong-type"} {
		var number int
		if err := Call(method, map[string]any{}, &number); err == nil {
			t.Fatalf("%s accepted an invalid host response", method)
		}
	}
	for _, input := range []any{func() {}, strings.Repeat("x", 65537)} {
		if err := Call("fixture.never", input, nil); err == nil {
			t.Fatal("invalid request crossed the host boundary")
		}
	}
	var result struct {
		Value string `json:"value"`
	}
	if err := Call("fixture.success", map[string]any{}, &result); err != nil || result.Value != "fixture result" {
		t.Fatal("valid host result was changed", err)
	}
	if err := Call("fixture.success", nil, nil); err != nil {
		t.Fatal("valid response without a result target failed", err)
	}
	if count := fileIO(1, 1, nil); count != 0 {
		t.Fatal("empty transfer invoked the host")
	}
}

func TestWASIStreamRoundTripRetiresHandlesAndPublishesOnlyOnCommit(t *testing.T) {
	resetSDKFixture(t)
	reader, err := OpenFile("state")
	if err != nil || reader.Size() != 16 {
		t.Fatal("file size changed", err)
	}
	if n, err := reader.Read(nil); n != 0 || err != nil {
		t.Fatal("empty read changed stream", err)
	}
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "original fixture" {
		t.Fatal("file bytes changed", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal("reader close was not idempotent", err)
	}
	if _, err := reader.Read(make([]byte, 1)); err == nil {
		t.Fatal("closed reader retained a capability")
	}
	if err := WriteFileFrom("state", strings.NewReader("replacement fixture")); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := ReadFileTo("state", &output); err != nil || output.String() != "replacement fixture" {
		t.Fatal("stream copy changed committed bytes", err)
	}
	writer, err := CreateFile("state")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("uncommitted")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal("writer close was not idempotent", err)
	}
	if err := writer.Commit(); err == nil {
		t.Fatal("aborted writer could commit")
	}
	if _, err := writer.Write([]byte("late")); err == nil {
		t.Fatal("aborted writer accepted bytes")
	}
	data, err = ReadFile("state")
	if err != nil || string(data) != "replacement fixture" {
		t.Fatal("abandoned write changed committed bytes", err)
	}
}

func TestWASIStreamsRejectHostTransferFailuresAndImpossibleCounts(t *testing.T) {
	resetSDKFixture(t)
	for _, handle := range []uint32{9001, 9002} {
		reader := &FileReader{handle: handle}
		if _, err := reader.Read(make([]byte, 2)); !errors.Is(err, errFileStream) {
			t.Fatal("invalid host read result accepted", err)
		}
	}
	for _, handle := range []uint32{9001, 9003} {
		writer := &FileWriter{handle: handle}
		if _, err := writer.Write([]byte("fixture")); !errors.Is(err, errFileStream) {
			t.Fatal("failed/short write accepted", err)
		}
		if _, err := writer.Write([]byte("retry")); !errors.Is(err, errFileStream) {
			t.Fatal("failed write was retried", err)
		}
		if err := writer.Commit(); !errors.Is(err, errFileStream) {
			t.Fatal("failed write could be committed", err)
		}
	}
	reader := &FileReader{handle: 9002}
	if _, err := reader.Read(make([]byte, 2*1024*1024)); !errors.Is(err, errFileStream) {
		t.Fatal("large read did not bound and validate the host transfer", err)
	}
}

type failedCopy struct{ err error }

func (f failedCopy) Read([]byte) (int, error)  { return 0, f.err }
func (f failedCopy) Write([]byte) (int, error) { return 0, f.err }

func TestWASIStorageHelpersPreserveCopyFailuresAndDecodeSecretBytes(t *testing.T) {
	resetSDKFixture(t)
	if err := WriteFile("state", []byte("replacement fixture")); err != nil {
		t.Fatal("positive storage setup failed", err)
	}
	for _, operation := range []func() error{
		func() error { _, err := OpenFile("denied"); return err },
		func() error { _, err := CreateFile("denied"); return err },
		func() error { return ReadFileTo("denied", io.Discard) },
		func() error { return WriteFileFrom("denied", strings.NewReader("fixture")) },
	} {
		if err := operation(); err == nil {
			t.Fatal("storage denial was hidden")
		}
	}
	failure := errors.New("fixture copy failed")
	if err := WriteFileFrom("state", failedCopy{failure}); !errors.Is(err, failure) {
		t.Fatal("source failure was hidden", err)
	}
	if err := ReadFileTo("state", failedCopy{failure}); !errors.Is(err, failure) {
		t.Fatal("destination failure was hidden", err)
	}
	reader, err := OpenFile("state")
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if n, err := reader.WriteTo(&output); err != nil || n != 19 || output.String() != "replacement fixture" {
		t.Fatal("reader fast path changed bytes", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	writer, err := CreateFile("state")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := writer.ReadFrom(strings.NewReader("replacement fixture")); err != nil || n != 19 {
		t.Fatal("writer fast path changed bytes", err)
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	secret, err := ReadSecret("token")
	if err != nil || string(secret) != "fixture-private-token" {
		t.Fatal("SDK changed encoded secret bytes", err)
	}
	clear(secret)
	files, err := ListFiles()
	if err != nil || len(files) != 1 || files[0].Name != "state" || files[0].Size != 19 {
		t.Fatal("SDK changed file metadata", err)
	}
	if err := DeleteFile("state"); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile("state", []byte("replacement fixture")); err != nil {
		t.Fatal(err)
	}
	data, err := ReadFile("state")
	if err != nil || string(data) != "replacement fixture" {
		t.Fatal("convenience write changed the committed bytes", err)
	}
}

func TestWASIIntegrationHelpersPreserveContracts(t *testing.T) {
	resetSDKFixture(t)
	records, err := LookupHosts([]string{"app.test"})
	if err != nil || len(records) != 1 || records[0].Name != "app.test" || records[0].Status != "resolved" {
		t.Fatal(records, err)
	}
	responses, err := GetMany("provider", []string{"/inventory"}, []string{"data"}, []string{"public"})
	if err != nil || len(responses) != 1 || string(responses[0].Selected["public"]) != `"inventory"` || responses[0].Source != "origin-fingerprint" {
		t.Fatal(responses, err)
	}
	response, err := Get("provider", "/inventory")
	if err != nil || string(response.Body) != "inventory" || response.Source != "origin-fingerprint" {
		t.Fatal(response, err)
	}
	schedule, err := GetSchedule()
	if err != nil || schedule.Version != 2 || schedule.IntervalMinutes != 15 || !schedule.Enabled {
		t.Fatal(schedule, err)
	}
	schedule.IntervalMinutes = 30
	schedule.Enabled = false
	schedule, err = SetSchedule(schedule)
	if err != nil || schedule.Version != 3 || schedule.Enabled {
		t.Fatal(schedule, err)
	}
	matches, err := MatchHosts("origin-fingerprint", []HostCandidate{{RemoteID: "qemu/100", Name: "app"}})
	if err != nil || len(matches) != 1 || !matches[0] {
		t.Fatal(matches, err)
	}

	result, err := ReconcileHosts("origin-fingerprint", []ImportedHost{{RemoteID: "qemu/100", Host: Host{Name: "app", Address: "app.test", Port: 22, Username: "root", CredentialID: "credential", Tags: []string{"linux"}}}}, []string{"qemu/100"}, true)
	if err != nil || result != (SyncResult{Created: 2, Deleted: 3}) {
		t.Fatal(result, err)
	}
}

func TestWASIActionReportHelpers(t *testing.T) {
	value, err := GetActionReport("sync")
	if err != nil || value.State != "failed" || value.Notification != "sent" {
		t.Fatal(value, err)
	}
	value, err = ConfigureActionReport(ReportOptions{Action: "sync", TargetID: "target", TargetVersion: 3, Version: 1})
	if err != nil || value.Version != 2 {
		t.Fatal(value, err)
	}
	choices, err := ListNotificationTargets()
	if err != nil || len(choices) != 1 || choices[0].ID != "target" || !choices[0].Enabled {
		t.Fatal(choices, err)
	}
}
