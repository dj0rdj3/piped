package update

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScratchHealthcheckCarriesPrivateUpgradeReadinessChallenge(t *testing.T) {
	const challenge = "synthetic-private-upgrade-challenge"
	reached := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		if r.URL.Path != "/api/ready" || r.Header.Get("X-Piped-Upgrade-Probe") != challenge {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err := json.NewEncoder(w).Encode(Metadata{Version: "v1.0.0"}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")
	if err := HealthcheckWithProbe(context.Background(), listen, "v1.0.0", challenge); err != nil || !reached {
		t.Fatal("trusted maintenance probe did not reach candidate readiness", err)
	}
	if err := Healthcheck(context.Background(), listen, "v1.0.0"); err == nil {
		t.Fatal("ordinary health request bypassed the pending commit gate")
	}
}
