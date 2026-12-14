package notifications

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"piped/internal/secrets"
	"piped/internal/store"
)

func TestRejectedNotificationEditsPreserveSavedTarget(t *testing.T) {
	service, _, actor, _ := notificationFixture(t)
	ctx := context.Background()
	valid := Input{Type: "webhook", Name: "Fixture", Method: "POST", ContentType: "text/plain", Body: "$job", Endpoint: &Endpoint{URL: "https://example.invalid/hook"}}
	saved, err := service.Save(ctx, actor, "", valid)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		change func(*Input)
	}{
		{"type", func(i *Input) { i.Type = "email" }},
		{"empty name", func(i *Input) { i.Name = " " }},
		{"long name", func(i *Input) { i.Name = strings.Repeat("n", 101) }},
		{"control name", func(i *Input) { i.Name = "hook\x00" }},
		{"method", func(i *Input) { i.Method = "DELETE" }},
		{"format", func(i *Input) { i.ContentType = "text/html" }},
		{"body size", func(i *Input) { i.Body = strings.Repeat("x", 65537) }},
		{"body null", func(i *Input) { i.Body = "x\x00" }},
		{"get body", func(i *Input) { i.Method = "GET" }},
		{"missing version", func(i *Input) { i.Version = 0 }},
		{"unknown placeholder", func(i *Input) { i.Body = "$missing" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := valid
			input.Version = saved.Version
			tc.change(&input)
			if _, err := service.Save(ctx, actor, saved.ID, input); !errors.Is(err, ErrInput) {
				t.Fatal("invalid edit accepted", err)
			}
			listed, err := service.List(ctx, actor)
			if err != nil || len(listed) != 1 || listed[0].Version != saved.Version || listed[0].Name != "Fixture" || listed[0].Body != "$job" {
				t.Fatal("invalid edit changed saved target", listed, err)
			}
		})
	}
	for _, input := range []Input{func() Input { i := valid; i.Version = 1; return i }(), func() Input { i := valid; i.Endpoint = nil; return i }()} {
		if _, err := service.Save(ctx, actor, "", input); !errors.Is(err, ErrInput) {
			t.Fatal("invalid create accepted", err)
		}
	}
	if _, err := service.Save(ctx, actor, "invalid", valid); !errors.Is(err, ErrInput) {
		t.Fatal("invalid identity accepted", err)
	}
	if err := service.Delete(ctx, actor, saved.ID, 0); !errors.Is(err, ErrInput) {
		t.Fatal("unversioned deletion accepted", err)
	}
	if err := service.Delete(ctx, actor, saved.ID, saved.Version); err != nil {
		t.Fatal(err)
	}
	listed, err := service.List(ctx, actor)
	if err != nil || len(listed) != 0 {
		t.Fatal("valid deletion failed", listed, err)
	}
}

func TestNotificationInitializationRequiresMatchingVaultAndAvailableStore(t *testing.T) {
	service, db, _, _ := notificationFixture(t)
	if _, err := New(context.Background(), db, nil); err == nil {
		t.Fatal("missing vault accepted")
	}
	other, err := secrets.New(bytes.Repeat([]byte{27}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), db, other); !errors.Is(err, secrets.ErrDecrypt) {
		t.Fatal("wrong vault accepted", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), db, service.vault); err == nil {
		t.Fatal("closed store accepted")
	}
}

type notificationTransport func(*http.Request) (*http.Response, error)

func (f notificationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDeliveryFailuresNeverExposeTransportCredentials(t *testing.T) {
	service, _, _, _ := notificationFixture(t)
	target := store.NotificationTarget{Type: "webhook", Method: "POST", ContentType: "text/plain", Body: "$job", Endpoint: &Endpoint{URL: "https://example.invalid/hook?token=private-fixture"}}
	service.client = &http.Client{Transport: notificationTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("private-fixture") })}
	if err := service.deliver(context.Background(), target, Event{}); err == nil || strings.Contains(err.Error(), "private-fixture") {
		t.Fatal("unsafe transport failure", err)
	}
	target.Method = "invalid method"
	if err := service.deliver(context.Background(), target, Event{}); err == nil || err.Error() != "cannot create webhook request" {
		t.Fatal("invalid method was accepted", err)
	}
	target.Endpoint = nil
	if err := service.deliver(context.Background(), target, Event{}); !errors.Is(err, ErrInput) {
		t.Fatal("missing endpoint accepted", err)
	}
}

func TestNotificationCancellationAndOutputFailureDoNotDeliverOrLeakCapacity(t *testing.T) {
	service, db, _, _ := notificationFixture(t)
	var requests atomic.Int64
	service.client = &http.Client{Transport: notificationTransport(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}
	connection := store.Connection{Host: store.Host{ID: "host", Name: "fixture"}, Notifications: []store.NotificationTarget{{ID: "target", Type: "webhook", Method: "POST", ContentType: "text/plain", Endpoint: &Endpoint{URL: "https://example.invalid"}}}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for range 4 {
		service.slots <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { service.NotifyHost(ctx, logger, "missing", "fixture", connection, "failed"); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled notification kept waiting for capacity")
	}
	for range 4 {
		<-service.slots
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	service.NotifyHost(context.Background(), logger, "missing", "fixture", connection, "failed")
	if requests.Load() != 0 || len(service.slots) != 0 {
		t.Fatal("output failure delivered a notification or leaked capacity")
	}
}

func TestSecretLookupRejectsCaseAmbiguityAndSupportsLiteralDollars(t *testing.T) {
	if _, ok := lookupSecret(map[string]string{"Token": "one", "TOKEN": "two"}, "token"); ok {
		t.Fatal("ambiguous secret resolved")
	}
	got, err := expandSecrets("price=$$5", nil, func(s string) string { return s })
	if err != nil || got != "price=$5" {
		t.Fatal("literal dollar changed", got, err)
	}
	if _, err := renderEndpoint(Endpoint{URL: "https://example.invalid/?token=$missing"}, nil); !errors.Is(err, ErrInput) {
		t.Fatal("unknown query secret accepted", err)
	}
	if _, err := renderEndpoint(Endpoint{URL: "https://example.invalid", Headers: map[string]string{"X-Token": "$missing"}}, nil); !errors.Is(err, ErrInput) {
		t.Fatal("unknown header secret accepted", err)
	}
}

func TestNotificationSecretCountUsesOtherwiseValidValues(t *testing.T) {
	value := "valid fixture"
	for _, count := range []int{16, 17} {
		inputs := make([]SecretInput, count)
		for i := range inputs {
			inputs[i] = SecretInput{Name: fmt.Sprintf("TOKEN_%d", i), Value: &value}
		}
		err := validateSecretInputs(inputs)
		if (err == nil) != (count == 16) {
			t.Fatal("notification secret count violated documented boundary", count, err)
		}
	}
}

func TestRenderRejectsInvalidStaticTextAndEndpoint(t *testing.T) {
	if _, err := Render(string([]byte{255}), "text/plain", Event{}); err == nil {
		t.Fatal("invalid static UTF-8 accepted")
	}
	if _, err := renderEndpoint(Endpoint{URL: "not a URL"}, nil); err == nil {
		t.Fatal("invalid endpoint rendered")
	}
}

type observedCancellation struct {
	context.Context
	once       sync.Once
	registered chan struct{}
}

func (c *observedCancellation) Done() <-chan struct{} {
	c.once.Do(func() { close(c.registered) })
	return c.Context.Done()
}

type notificationOutputFunc func(context.Context, string, string) (string, error)

func (f notificationOutputFunc) NotificationOutput(ctx context.Context, run, host string) (string, error) {
	return f(ctx, run, host)
}

func TestNotificationCancellationWhileWaitingAndAfterOutputReadCannotDeliver(t *testing.T) {
	for _, scenario := range []string{"waiting for capacity", "after output read"} {
		t.Run(scenario, func(t *testing.T) {
			service, _, _, _ := notificationFixture(t)
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := &observedCancellation{Context: parent, registered: make(chan struct{})}
			var reads atomic.Int32
			service.output = notificationOutputFunc(func(context.Context, string, string) (string, error) {
				reads.Add(1)
				cancel()
				return "private output", nil
			})
			service.client.Transport = notificationTransport(func(*http.Request) (*http.Response, error) {
				t.Error("cancelled completion delivered webhook")
				return nil, errors.New("unexpected delivery")
			})
			if scenario == "waiting for capacity" {
				for range 4 {
					service.slots <- struct{}{}
				}
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				service.NotifyHost(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), "run", "job", store.Connection{Host: store.Host{ID: "host"}, Notifications: []store.NotificationTarget{{ID: "hook"}}}, "succeeded")
			}()
			if scenario == "waiting for capacity" {
				select {
				case <-ctx.registered:
					cancel()
				case <-time.After(time.Second):
					t.Fatal("delivery did not register cancellation")
				}
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("cancelled notification retained capacity")
			}
			wantReads := int32(1)
			wantSlots := 0
			if scenario == "waiting for capacity" {
				wantReads = 0
				wantSlots = 4
			}
			if reads.Load() != wantReads || len(service.slots) != wantSlots {
				t.Fatal("cancelled notification read output or leaked another delivery's capacity", reads.Load(), len(service.slots))
			}
		})
	}
}

func TestNotifyOnlyOnFailSuppressesSuccessBeforeReadingOutput(t *testing.T) {
	service, _, _, _ := notificationFixture(t)
	reads := 0
	service.output = notificationOutputFunc(func(context.Context, string, string) (string, error) {
		reads++
		return "masked output", nil
	})
	var deliveries []string
	service.client = &http.Client{Transport: notificationTransport(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		deliveries = append(deliveries, string(body))
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	connection := store.Connection{NotificationPolicy: "non_success", Host: store.Host{ID: "host", Name: "Host"}, Notifications: []store.NotificationTarget{{ID: "hook", Type: "webhook", Method: "POST", ContentType: "text/plain", Body: "$status", Endpoint: &Endpoint{URL: "https://example.invalid/hook"}}}}
	service.NotifyHost(context.Background(), logger, "run", "Job", connection, "succeeded")
	if reads != 0 || len(deliveries) != 0 {
		t.Fatal("successful host accessed output or delivered a failure notification")
	}
	for _, status := range []string{"failed", "cancelled", "interrupted", "skipped"} {
		service.NotifyHost(context.Background(), logger, "run", "Job", connection, status)
		if deliveries[len(deliveries)-1] != status {
			t.Fatal("non-success notification missing or wrong", deliveries)
		}
	}
	connection.NotificationPolicy = "always"
	service.NotifyHost(context.Background(), logger, "run", "Job", connection, "succeeded")
	if reads != 5 || len(deliveries) != 5 || deliveries[4] != "succeeded" || len(service.slots) != 0 {
		t.Fatal("all-outcomes notification or capacity release failed", reads, deliveries)
	}
}
