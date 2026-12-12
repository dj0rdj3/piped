package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"piped/internal/access"
)

const APIKeyPrefix = "piped_dev_" // #nosec G101 -- Public token namespace; every issued token contains 256 random bits.
const UserAPIKeyPrefix = "piped_key_"

var ErrAPIKeyInput = errors.New("invalid API key settings")

func NewAPIKey(user access.User, name string, scopes []string, lifetime time.Duration) (access.APIKey, string, error) {
	if lifetime == 0 {
		return access.APIKey{}, "", ErrAPIKeyInput
	}
	return newAPIKey(user, name, scopes, lifetime, APIKeyPrefix)
}

func NewUserAPIKey(user access.User, name string, scopes []string, lifetime time.Duration) (access.APIKey, string, error) {
	key, token, err := newAPIKey(user, name, scopes, lifetime, UserAPIKeyPrefix)
	key.Purpose = "production"
	return key, token, err
}

func APIKeyScopes() []string {
	return []string{
		access.ScopePluginsRead, access.ScopePluginsInvoke, access.ScopePluginsWrite, access.ScopePluginsSecrets,
		access.ScopeUsersRead, access.ScopeUsersWrite,
		access.ScopeCredentialsRead, access.ScopeCredentialsWrite,
		access.ScopeHostsRead, access.ScopeHostsWrite,
		access.ScopeJobsRead, access.ScopeJobsWrite,
		access.ScopeRunsRead, access.ScopeRunsWrite,
		access.ScopeNotificationsRead, access.ScopeNotificationsWrite,
	}
}

func newAPIKey(user access.User, name string, scopes []string, lifetime time.Duration, prefix string) (access.APIKey, string, error) {
	name = strings.TrimSpace(name)
	if lifetime != 0 && (lifetime < time.Hour || lifetime > 90*24*time.Hour) {
		return access.APIKey{}, "", ErrAPIKeyInput
	}
	if !utf8.ValidString(name) || len(name) == 0 || utf8.RuneCountInString(name) > 100 {
		return access.APIKey{}, "", ErrAPIKeyInput
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return access.APIKey{}, "", ErrAPIKeyInput
		}
	}
	allowed := APIKeyScopes()
	if len(scopes) == 0 || len(scopes) > len(allowed) {
		return access.APIKey{}, "", ErrAPIKeyInput
	}
	scopes = slices.Clone(scopes)
	slices.Sort(scopes)
	for i, scope := range scopes {
		if !slices.Contains(allowed, scope) || i > 0 && scopes[i-1] == scope {
			return access.APIKey{}, "", ErrAPIKeyInput
		}
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	token := prefix + base64.RawURLEncoding.EncodeToString(randomBytes())
	now := time.Now()
	key := access.APIKey{
		ID:        hex.EncodeToString(id),
		Name:      name,
		UserID:    user.ID,
		Username:  user.Username,
		Scopes:    scopes,
		CreatedAt: now.Unix(),
	}
	if lifetime > 0 {
		key.ExpiresAt = now.Add(lifetime).Unix()
	}
	return key, token, nil
}

// CreateUserAPIKey returns the one-time token only after its digest is committed
// under the owner's fresh browser-session authority.
func (s *Service) CreateUserAPIKey(ctx context.Context, actor access.Actor, name string, scopes []string, lifetime time.Duration) (access.APIKey, string, error) {
	key, token, err := NewUserAPIKey(actor.User, name, scopes, lifetime)
	if err != nil {
		return access.APIKey{}, "", err
	}
	if err := s.Store.CreateUserAPIKey(ctx, actor, key, TokenHash(token)); err != nil {
		return access.APIKey{}, "", err
	}
	return key, token, nil
}

// ResolveAPIKey is an explicit development capability, never a reflected service method.
func ResolveAPIKey(ctx context.Context, s *Service, token string) (access.Actor, error) {
	return s.resolveAPIKey(ctx, token, APIKeyPrefix, "development")
}

// ResolveUserAPIKey never accepts internal development keys, even on loopback.
func (s *Service) ResolveUserAPIKey(ctx context.Context, token string) (access.Actor, error) {
	return s.resolveAPIKey(ctx, token, UserAPIKeyPrefix, "production")
}

func (s *Service) resolveAPIKey(ctx context.Context, token, prefix, purpose string) (access.Actor, error) {
	if !strings.HasPrefix(token, prefix) || len(token) != len(prefix)+43 {
		return access.Actor{}, access.ErrUnauthorized
	}
	actor, err := s.Store.ResolveAPIKey(ctx, TokenHash(token), time.Now().Unix())
	if err != nil {
		return access.Actor{}, err
	}
	if actor.APIKeyPurpose() != purpose {
		return access.Actor{}, access.ErrUnauthorized
	}
	return actor, nil
}
