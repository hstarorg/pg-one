package biz

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hstarorg/pg-one/internal/data"
	"golang.org/x/crypto/argon2"
)

var (
	ErrSetupDisabled = errors.New("setup token is unavailable")
	ErrSetupToken    = errors.New("invalid setup token")
	ErrInitialized   = errors.New("administrator already exists")
	ErrCredentials   = errors.New("incorrect username or password")
	ErrSession       = errors.New("session is missing or expired")
	ErrAuthBusy      = errors.New("authentication is busy")
)

const SessionLifetime = 12 * time.Hour

type Session struct {
	ExpiresAt time.Time
	tokenHash string
	admin     data.AdminRecord
}

func (s Session) Username() string { return s.admin.Username }

type Auth struct {
	store       *data.AuthStore
	setupDigest [sha256.Size]byte
	setupOn     bool
	hashSlots   chan struct{}
}

func NewAuth(store *data.AuthStore, setupToken string) *Auth {
	return &Auth{
		store:       store,
		setupDigest: sha256.Sum256([]byte(setupToken)),
		setupOn:     setupToken != "",
		hashSlots:   make(chan struct{}, 2),
	}
}

func (a *Auth) Initialized(ctx context.Context) (bool, error) {
	_, found, err := a.store.Admin(ctx)
	return found, err
}

func (a *Auth) Setup(ctx context.Context, setupToken, username, password string) error {
	initialized, err := a.Initialized(ctx)
	if err != nil {
		return err
	}
	if initialized {
		return ErrInitialized
	}
	if !a.setupOn {
		return ErrSetupDisabled
	}
	provided := sha256.Sum256([]byte(setupToken))
	if !hmac.Equal(provided[:], a.setupDigest[:]) {
		return ErrSetupToken
	}
	username = strings.TrimSpace(username)
	if utf8.RuneCountInString(username) < 1 || len(username) > 64 {
		return &FieldError{Field: "username", Message: "Enter a username between 1 and 64 bytes."}
	}
	if err := validatePassword(password); err != nil {
		return err
	}
	var created bool
	err = a.withHashSlot(func() error {
		hash, err := makePasswordHash(password)
		if err != nil {
			return err
		}
		created, err = a.store.CreateAdmin(ctx, data.AdminRecord{ID: 1, Username: username, PasswordHash: hash}, time.Now())
		return err
	})
	if err != nil {
		return err
	}
	if !created {
		return ErrInitialized
	}
	return nil
}

type SignIn struct {
	Token     string
	Username  string
	ExpiresAt time.Time
}

func (a *Auth) Login(ctx context.Context, username, password string) (SignIn, error) {
	if len(username) > 64 || len(password) > 1024 {
		return SignIn{}, ErrCredentials
	}
	admin, found, err := a.store.Admin(ctx)
	if err != nil {
		return SignIn{}, err
	}
	err = a.withHashSlot(func() error {
		if !found || !passwordMatches(admin.PasswordHash, password) || !hmac.Equal([]byte(admin.Username), []byte(strings.TrimSpace(username))) {
			return ErrCredentials
		}
		return nil
	})
	if err != nil {
		return SignIn{}, err
	}
	token, err := randomToken()
	if err != nil {
		return SignIn{}, err
	}
	now := time.Now()
	signIn := SignIn{
		Token: token, Username: admin.Username,
		ExpiresAt: now.Add(SessionLifetime),
	}
	created, err := a.store.CreateSession(ctx, data.SessionRecord{
		ID: rand.Text(), TokenHash: tokenHash(token),
		Admin: admin, ExpiresAt: signIn.ExpiresAt,
	}, now)
	if err != nil {
		return SignIn{}, err
	}
	if !created {
		return SignIn{}, ErrCredentials
	}
	return signIn, nil
}

func (a *Auth) Authenticate(ctx context.Context, token string) (Session, error) {
	if len(token) != base64.RawURLEncoding.EncodedLen(32) {
		return Session{}, ErrSession
	}
	record, found, err := a.store.Session(ctx, tokenHash(token), time.Now())
	if err != nil {
		return Session{}, err
	}
	if !found {
		return Session{}, ErrSession
	}
	return Session{
		ExpiresAt: record.ExpiresAt,
		tokenHash: record.TokenHash,
		admin:     record.Admin,
	}, nil
}

func (a *Auth) Logout(ctx context.Context, session Session) error {
	return a.store.RevokeSession(ctx, session.tokenHash, time.Now())
}

func (a *Auth) ChangePassword(ctx context.Context, session Session, currentPassword, newPassword string) error {
	if err := validatePassword(newPassword); err != nil {
		return err
	}
	return a.withHashSlot(func() error {
		if len(currentPassword) > 1024 || !passwordMatches(session.admin.PasswordHash, currentPassword) {
			return ErrCredentials
		}
		hash, err := makePasswordHash(newPassword)
		if err != nil {
			return err
		}
		changed, err := a.store.ChangePassword(ctx, session.admin, hash, time.Now())
		if err != nil {
			return err
		}
		if !changed {
			return ErrSession
		}
		return nil
	})
}

type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Message }

func validatePassword(password string) error {
	if utf8.RuneCountInString(password) < 12 || len(password) > 1024 {
		return &FieldError{Field: "password", Message: "Use at least 12 characters and at most 1,024 bytes."}
	}
	return nil
}

func (a *Auth) withHashSlot(run func() error) error {
	select {
	case a.hashSlots <- struct{}{}:
		defer func() { <-a.hashSlots }()
		return run()
	default:
		return ErrAuthBusy
	}
}

func makePasswordHash(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}
	hash := argon2.IDKey([]byte(password), salt, 3, 64*1024, 1, 32)
	return "argon2id-v1$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(hash), nil
}

func passwordMatches(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 3 || parts[0] != "argon2id-v1" {
		return false
	}
	salt, saltErr := base64.RawStdEncoding.DecodeString(parts[1])
	hash, hashErr := base64.RawStdEncoding.DecodeString(parts[2])
	if saltErr != nil || hashErr != nil || len(salt) != 16 || len(hash) != 32 {
		return false
	}
	return hmac.Equal(hash, argon2.IDKey([]byte(password), salt, 3, 64*1024, 1, 32))
}

func randomToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func tokenHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(hash[:])
}
