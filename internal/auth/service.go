package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"piped/internal/access"
	"piped/internal/problem"
)

var ErrCredentials = errors.New("invalid username or password")

const SessionLifetime = 8 * time.Hour

type Service struct {
	Store     Repository
	Hasher    *Hasher
	dummyHash string
}

func New(s Repository) *Service {
	reference := make([]byte, 48)
	_, _ = rand.Read(reference)
	defer clear(reference)
	// Unknown identities still perform the same bounded Argon2id derivation.
	// Their comparison target is random and cannot authenticate an account.
	dummy := passwordHashPrefix +
		base64.RawStdEncoding.EncodeToString(reference[:16]) + "$" +
		base64.RawStdEncoding.EncodeToString(reference[16:])
	return &Service{Store: s, Hasher: NewHasher(), dummyHash: dummy}
}

func randomBytes() []byte {
	b := make([]byte, 32)
	// crypto/rand.Read terminates on an operating-system entropy failure in Go 1.24+.
	_, _ = rand.Read(b)
	return b
}

func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Service) Login(ctx context.Context, username, password string) (access.User, string, error) {
	name, nameErr := NormalizeUsername(username)
	u, err := s.Store.UserByName(ctx, name)
	if err != nil && !errors.Is(err, problem.ErrNotFound) {
		return access.User{}, "", err
	}
	hash := u.PasswordHash
	if errors.Is(err, problem.ErrNotFound) || nameErr != nil {
		hash = s.dummyHash
	}
	ok, err := s.Hasher.Verify(hash, password)
	if err != nil {
		return access.User{}, "", err
	}
	if !ok || u.ID == 0 || nameErr != nil {
		return access.User{}, "", ErrCredentials
	}
	token := base64.RawURLEncoding.EncodeToString(randomBytes())
	now := time.Now()
	if err := s.Store.CreateSession(ctx, u, TokenHash(token), now.Unix(), now.Add(SessionLifetime).Unix()); err != nil {
		if errors.Is(err, access.ErrUnauthorized) {
			return access.User{}, "", ErrCredentials
		}
		return access.User{}, "", err
	}
	return u.User, token, nil
}

func (s *Service) Resolve(ctx context.Context, token string) (access.Actor, error) {
	if len(token) != 43 {
		return access.Actor{}, access.ErrUnauthorized
	}
	return s.Store.Session(ctx, TokenHash(token), time.Now().Unix())
}

func (s *Service) Reauthenticate(ctx context.Context, actor access.Actor, password string) error {
	hash, err := s.Store.ReauthenticationHash(ctx, actor)
	if err != nil {
		return err
	}
	ok, err := s.Hasher.Verify(hash, password)
	if err != nil {
		return err
	}
	if !ok {
		return ErrCredentials
	}
	return nil
}

func (s *Service) InitAdmin(ctx context.Context, username, password string) (access.User, error) {
	name, err := NormalizeUsername(username)
	if err != nil {
		return access.User{}, err
	}
	hash, err := s.Hasher.Hash(password)
	if err != nil {
		return access.User{}, err
	}
	account, err := s.Store.InitAdmin(ctx, name, hash)
	return account.User, err
}
