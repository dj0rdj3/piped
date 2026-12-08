package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestUserSettingsPersistenceAndOwnership(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	user, err := s.InitAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if user.Settings != DefaultUserSettings() {
		t.Fatalf("unexpected defaults: %+v", user.Settings)
	}
	actor := actorFor(t, s, user, "settings-session")
	for _, color := range []string{"lime", "emerald", "sky", "violet", "rose", "amber"} {
		choice := DefaultUserSettings()
		choice.AccentColor = color
		if err := s.SaveUserSettings(ctx, actor, choice); err != nil {
			t.Fatalf("supported accent %s was rejected: %v", color, err)
		}
		stored, err := s.UserByName(ctx, user.Username)
		if err != nil || stored.Settings != choice {
			t.Fatalf("accent %s was not persisted: %+v %v", color, stored.Settings, err)
		}
	}
	other, err := s.CreateUser(ctx, actor, "other", "hash")
	if err != nil {
		t.Fatal(err)
	}
	settings := UserSettings{AccentColor: "violet", TerminalFont: "dejavu", TerminalFontSize: 18}
	if err := s.SaveUserSettings(ctx, actor, settings); err != nil {
		t.Fatal(err)
	}
	// A stale preference snapshot must not invalidate a still-valid session.
	if err := s.SaveUserSettings(ctx, actor, settings); err != nil {
		t.Fatal(err)
	}
	stored, err := s.UserByName(ctx, user.Username)
	if err != nil || stored.Settings != settings || stored.PasswordHash != user.PasswordHash {
		t.Fatalf("settings were not persisted independently: %+v %v", stored.Settings, err)
	}
	session, err := s.Session(ctx, actor.SessionHash(), time.Now().Unix())
	if err != nil || session.Settings != settings {
		t.Fatalf("session did not load saved preferences: %+v %v", session.Settings, err)
	}
	untouched, err := s.UserByName(ctx, other.Username)
	if err != nil || untouched.Settings != DefaultUserSettings() {
		t.Fatalf("another account's settings changed: %+v %v", untouched.Settings, err)
	}
	for _, invalid := range []UserSettings{
		{AccentColor: "url(https://example.invalid)", TerminalFont: "system", TerminalFontSize: 12},
		{AccentColor: "lime", TerminalFont: "url(https://example.invalid)", TerminalFontSize: 12},
		{AccentColor: "lime", TerminalFont: "system", TerminalFontSize: 0},
		{AccentColor: "lime", TerminalFont: "system", TerminalFontSize: 9},
		{AccentColor: "lime", TerminalFont: "system", TerminalFontSize: 33},
	} {
		if err := s.SaveUserSettings(ctx, actor, invalid); err == nil {
			t.Fatalf("accepted invalid settings: %+v", invalid)
		}
	}
	stored, err = s.UserByName(ctx, user.Username)
	if err != nil || stored.Settings != settings {
		t.Fatalf("invalid settings changed stored preferences: %+v %v", stored.Settings, err)
	}
	forged := actor
	forged.User = other.User
	if err := s.SaveUserSettings(ctx, forged, settings); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("forged owner was authorized: %v", err)
	}
	if err := s.DeleteSession(ctx, actor.SessionHash()); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveUserSettings(ctx, actor, settings); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked session saved settings: %v", err)
	}
}
