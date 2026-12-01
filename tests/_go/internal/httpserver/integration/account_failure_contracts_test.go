package integration

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"piped/internal/store"
)

func TestRejectedAccountMutationsPreserveAuthenticationAndAccounts(t *testing.T) {
	h := newHarness(t, false)
	cookie := h.login(t, "admin", testPassword)
	expect(t, h.request("POST", "/api/users", map[string]any{"username": "other", "password": testPassword, "current_password": testPassword}, cookie), 201)
	listed := h.request("GET", "/api/users", nil, cookie)
	expect(t, listed, 200)
	var users struct {
		Users []store.User `json:"users"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &users); err != nil || len(users.Users) != 2 {
		t.Fatal("account fixture was not created", err)
	}
	var otherID int64
	for _, user := range users.Users {
		if user.Username == "other" {
			otherID = user.ID
		}
	}
	if otherID == 0 {
		t.Fatal("account fixture has no other administrator")
	}
	path := "/api/users/" + strconv.FormatInt(otherID, 10)
	expect(t, h.request("DELETE", path, map[string]any{"current_password": "wrong-fixture-password"}, cookie), 401)
	expect(t, h.request("POST", path+"/password", map[string]any{"password": "replacement-fixture-password", "current_password": "wrong-fixture-password"}, cookie), 401)
	expect(t, h.request("DELETE", "/api/users/999999", map[string]any{"current_password": testPassword}, cookie), 404)
	expect(t, h.request("POST", "/api/users/invalid/password", map[string]any{"password": "replacement-fixture-password", "current_password": testPassword}, cookie), 400)
	expect(t, h.request("POST", path+"/password", map[string]any{"password": "short", "current_password": testPassword}, cookie), 400)
	expect(t, h.request("PATCH", "/api/credentials/"+strings.Repeat("a", 32), map[string]any{"name": "Missing fixture"}, cookie), 404)
	expect(t, h.request("GET", "/api/auth/me", nil, cookie), 200)
	h.login(t, "other", testPassword)
}
