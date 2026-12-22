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
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hstarorg/pg-one/internal/data"
	"golang.org/x/crypto/argon2"
	"golang.org/x/time/rate"
)

var (
	ErrInitialized     = errors.New("administrator already exists")
	ErrCredentials     = errors.New("incorrect username or password")
	ErrSession         = errors.New("session is missing or expired")
	ErrAuthBusy        = errors.New("authentication is busy")
	ErrAuthRateLimited = errors.New("too many failed sign-in attempts")
)

const SessionLifetime = 12 * time.Hour

type Session struct {
	ExpiresAt time.Time
	tokenHash string
	admin     data.AdminRecord
}

func (s Session) Username() string { return s.admin.Username }

type clientIPKey struct{}

func WithClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, strings.TrimSpace(ip))
}

func clientIPFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(clientIPKey{}).(string); ok && v != "" {
		return v
	}
	return "unknown"
}

type ipFailBucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

type Auth struct {
	store     *data.AuthStore
	audit     *data.AuditStore
	hashSlots chan struct{}

	rateMu      sync.Mutex
	failBuckets map[string]*ipFailBucket
}

func NewAuth(store *data.AuthStore) *Auth {
	return &Auth{
		store:       store,
		hashSlots:   make(chan struct{}, 2),
		failBuckets: make(map[string]*ipFailBucket),
	}
}

func (a *Auth) SetAuditStore(audit *data.AuditStore) {
	a.audit = audit
}

func (a *Auth) Initialized(ctx context.Context) (bool, error) {
	_, found, err := a.store.Admin(ctx)
	return found, err
}

func (a *Auth) Setup(ctx context.Context, username, password string) error {
	initialized, err := a.Initialized(ctx)
	if err != nil {
		return err
	}
	if initialized {
		return ErrInitialized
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
	a.recordAuthAudit(ctx, username, "auth.setup", "succeeded", fmt.Sprintf("Initialized administrator account %q (ip=%s)", username, clientIPFromContext(ctx)))
	return nil
}

type SignIn struct {
	Token     string
	Username  string
	ExpiresAt time.Time
}

func (a *Auth) Login(ctx context.Context, username, password string) (SignIn, error) {
	clientIP := clientIPFromContext(ctx)
	if !a.hasLoginBudget(clientIP) {
		a.recordAuthAudit(ctx, strings.TrimSpace(username), "auth.login", "failed", fmt.Sprintf("Rate-limited sign-in attempt (ip=%s)", clientIP))
		return SignIn{}, ErrAuthRateLimited
	}
	if len(username) > 64 || len(password) > 1024 {
		a.consumeLoginFailure(clientIP)
		a.recordAuthAudit(ctx, "admin", "auth.login", "failed", fmt.Sprintf("Rejected sign-in with out-of-bounds credentials (ip=%s)", clientIP))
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
		if errors.Is(err, ErrCredentials) {
			a.consumeLoginFailure(clientIP)
			actor := strings.TrimSpace(username)
			if actor == "" || len(actor) > 64 {
				actor = "anonymous"
			}
			a.recordAuthAudit(ctx, actor, "auth.login", "failed", fmt.Sprintf("Failed sign-in attempt (ip=%s)", clientIP))
		}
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
	a.clearLoginFailures(clientIP)
	a.recordAuthAudit(ctx, admin.Username, "auth.login", "succeeded", fmt.Sprintf("Administrator signed in (ip=%s)", clientIP))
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
	if err := a.store.RevokeSession(ctx, session.tokenHash, time.Now()); err != nil {
		return err
	}
	a.recordAuthAudit(ctx, session.Username(), "auth.logout", "succeeded", fmt.Sprintf("Administrator signed out (ip=%s)", clientIPFromContext(ctx)))
	return nil
}

func (a *Auth) ChangePassword(ctx context.Context, session Session, currentPassword, newPassword string) error {
	if err := validatePassword(newPassword); err != nil {
		return err
	}
	err := a.withHashSlot(func() error {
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
	if errors.Is(err, ErrCredentials) {
		a.recordAuthAudit(ctx, session.Username(), "auth.password_changed", "failed", fmt.Sprintf("Password change rejected due to incorrect current password (ip=%s)", clientIPFromContext(ctx)))
		return err
	}
	if err != nil {
		return err
	}
	a.recordAuthAudit(ctx, session.Username(), "auth.password_changed", "succeeded", fmt.Sprintf("Rotated administrator password and revoked active sessions (ip=%s)", clientIPFromContext(ctx)))
	return nil
}

type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Message }

func validatePassword(password string) error {
	if utf8.RuneCountInString(password) < 8 || len(password) > 1024 {
		return &FieldError{Field: "password", Message: "Use at least 8 characters and at most 1,024 bytes."}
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

const (
	loginFailRefillInterval = 12 * time.Second // 5 failed attempts / min sustained
	loginFailBurst          = 8
	maxTrackedLoginIPs      = 1024
)

func (a *Auth) getOrCreateFailLimiterLocked(ip string, now time.Time) *rate.Limiter {
	if b, ok := a.failBuckets[ip]; ok {
		b.lastSeen = now
		return b.limiter
	}
	if len(a.failBuckets) >= maxTrackedLoginIPs {
		cutoff := now.Add(-30 * time.Minute)
		for k, v := range a.failBuckets {
			if v.lastSeen.Before(cutoff) {
				delete(a.failBuckets, k)
			}
		}
		if len(a.failBuckets) >= maxTrackedLoginIPs {
			for k := range a.failBuckets {
				delete(a.failBuckets, k)
				break
			}
		}
	}
	lim := rate.NewLimiter(rate.Every(loginFailRefillInterval), loginFailBurst)
	a.failBuckets[ip] = &ipFailBucket{limiter: lim, lastSeen: now}
	return lim
}

func (a *Auth) hasLoginBudget(ip string) bool {
	now := time.Now()
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	b, ok := a.failBuckets[ip]
	if !ok {
		return true
	}
	b.lastSeen = now
	return b.limiter.TokensAt(now) >= 1
}

func (a *Auth) consumeLoginFailure(ip string) {
	now := time.Now()
	a.rateMu.Lock()
	lim := a.getOrCreateFailLimiterLocked(ip, now)
	lim.AllowN(now, 1)
	a.rateMu.Unlock()
}

func (a *Auth) clearLoginFailures(ip string) {
	a.rateMu.Lock()
	delete(a.failBuckets, ip)
	a.rateMu.Unlock()
}

func (a *Auth) recordAuthAudit(ctx context.Context, actor, action, outcome, detail string) {
	if a.audit == nil {
		return
	}
	if strings.TrimSpace(actor) == "" {
		actor = "admin"
	}
	_, _ = a.audit.Append(context.Background(), data.AuditEventRecord{
		ActorType: "admin",
		ActorName: actor,
		Action:    action,
		Outcome:   outcome,
		Target:    "account:" + actor,
		Detail:    detail,
		CreatedAt: time.Now().UTC(),
	})
}
