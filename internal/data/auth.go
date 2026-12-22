package data

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type AdminRecord struct {
	ID           int
	Username     string
	PasswordHash string
}

type SessionRecord struct {
	ID        string
	TokenHash string
	Admin     AdminRecord
	ExpiresAt time.Time
}

type AuthStore struct {
	db *sql.DB
}

func NewAuthStore(db *sql.DB) *AuthStore {
	return &AuthStore{db: db}
}

func (s *AuthStore) Admin(ctx context.Context) (AdminRecord, bool, error) {
	var admin AdminRecord
	err := s.db.QueryRowContext(ctx, "SELECT id, username, password_hash FROM admins WHERE id = 1").
		Scan(&admin.ID, &admin.Username, &admin.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return AdminRecord{}, false, nil
	}
	return admin, err == nil, err
}

func (s *AuthStore) CreateAdmin(ctx context.Context, admin AdminRecord, now time.Time) (bool, error) {
	return affected(s.db.ExecContext(ctx, `
		INSERT INTO admins (id, username, password_hash, created_at, password_changed_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (id) DO NOTHING`,
		admin.ID, admin.Username, admin.PasswordHash, now.UnixMilli(), now.UnixMilli()))
}

func (s *AuthStore) CreateSession(ctx context.Context, session SessionRecord, now time.Time) (bool, error) {
	return affected(s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, admin_id, token_hash, created_at, expires_at)
		SELECT ?, id, ?, ?, ? FROM admins WHERE id = ? AND password_hash = ?`,
		session.ID, session.TokenHash, now.UnixMilli(),
		session.ExpiresAt.UnixMilli(), session.Admin.ID, session.Admin.PasswordHash))
}

func (s *AuthStore) Session(ctx context.Context, hash string, now time.Time) (SessionRecord, bool, error) {
	var session SessionRecord
	var expiresAt int64
	err := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.token_hash, s.expires_at, a.id, a.username, a.password_hash
		FROM sessions s JOIN admins a ON a.id = s.admin_id
		WHERE s.token_hash = ? AND s.revoked_at IS NULL AND s.expires_at > ?`, hash, now.UnixMilli()).
		Scan(&session.ID, &session.TokenHash, &expiresAt,
			&session.Admin.ID, &session.Admin.Username, &session.Admin.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionRecord{}, false, nil
	}
	session.ExpiresAt = time.UnixMilli(expiresAt).UTC()
	return session, err == nil, err
}

func (s *AuthStore) RevokeSession(ctx context.Context, hash string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, "UPDATE sessions SET revoked_at = ? WHERE token_hash = ? AND revoked_at IS NULL", now.UnixMilli(), hash)
	return err
}

func (s *AuthStore) ChangePassword(ctx context.Context, admin AdminRecord, hash string, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	changed, err := affected(tx.ExecContext(ctx, `
		UPDATE admins SET password_hash = ?, password_changed_at = ?
		WHERE id = ? AND password_hash = ?`, hash, now.UnixMilli(), admin.ID, admin.PasswordHash))
	if err != nil || !changed {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE sessions SET revoked_at = ? WHERE admin_id = ? AND revoked_at IS NULL", now.UnixMilli(), admin.ID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// PruneExpiredSessions deletes expired sessions and revoked sessions older than revokedGrace.
func (s *AuthStore) PruneExpiredSessions(ctx context.Context, now time.Time, revokedGrace time.Duration) (int64, error) {
	nowMs := now.UTC().UnixMilli()
	revokedCutoffMs := now.UTC().Add(-revokedGrace).UnixMilli()
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM sessions
		WHERE expires_at <= ?
		   OR (revoked_at IS NOT NULL AND revoked_at <= ?)
	`, nowMs, revokedCutoffMs)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func affected(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}
