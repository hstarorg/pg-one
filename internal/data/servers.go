package data

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type ServerConnectionRecord struct {
	ID                   string
	ServerID             string
	Purpose              string // "admin" | "query"
	Username             string
	CredentialCiphertext string
	Revision             int
	UpdatedAt            time.Time
}

type ServerRecord struct {
	ID                  string
	Name                string
	Host                string
	Port                int
	MaintenanceDatabase string
	TLSMode             string
	CARef               string
	SystemIdentifier    string
	PGVersion           string
	ProbeJSON           string
	TargetRevision      int
	CreatedAt           time.Time
	UpdatedAt           time.Time
	RetiredAt           *time.Time

	AdminConn ServerConnectionRecord
	QueryConn *ServerConnectionRecord
}

type ServerStore struct {
	db *sql.DB
}

func NewServerStore(db *sql.DB) *ServerStore {
	return &ServerStore{db: db}
}

func (s *ServerStore) ListActive(ctx context.Context) ([]ServerRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			srv.id, srv.name, srv.host, srv.port, srv.maintenance_database,
			srv.tls_mode, COALESCE(srv.ca_ref, ''), COALESCE(srv.system_identifier, ''),
			COALESCE(srv.pg_version, ''), COALESCE(srv.probe_json, ''),
			srv.target_revision, srv.created_at, srv.updated_at,
			adm.id, adm.username, adm.credential_ciphertext, adm.revision, adm.updated_at,
			COALESCE(qry.id, ''), COALESCE(qry.username, ''), COALESCE(qry.credential_ciphertext, ''),
			COALESCE(qry.revision, 0), COALESCE(qry.updated_at, 0)
		FROM servers srv
		JOIN server_connections adm ON adm.server_id = srv.id AND adm.purpose = 'admin'
		LEFT JOIN server_connections qry ON qry.server_id = srv.id AND qry.purpose = 'query'
		WHERE srv.retired_at IS NULL
		ORDER BY srv.created_at ASC, srv.id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []ServerRecord
	for rows.Next() {
		rec, err := scanServerRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, rec)
	}
	return result, rows.Err()
}

type RetiredServer struct {
	ID        string
	Name      string
	RetiredAt time.Time
}

func (s *ServerStore) ListRetired(ctx context.Context) ([]RetiredServer, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, retired_at FROM servers
		WHERE retired_at IS NOT NULL
		ORDER BY retired_at DESC, id DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var servers []RetiredServer
	for rows.Next() {
		var server RetiredServer
		var retiredAt int64
		if err := rows.Scan(&server.ID, &server.Name, &retiredAt); err != nil {
			return nil, err
		}
		server.RetiredAt = time.UnixMilli(retiredAt).UTC()
		servers = append(servers, server)
	}
	return servers, rows.Err()
}

func (s *ServerStore) GetActive(ctx context.Context, id string) (ServerRecord, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT
			srv.id, srv.name, srv.host, srv.port, srv.maintenance_database,
			srv.tls_mode, COALESCE(srv.ca_ref, ''), COALESCE(srv.system_identifier, ''),
			COALESCE(srv.pg_version, ''), COALESCE(srv.probe_json, ''),
			srv.target_revision, srv.created_at, srv.updated_at,
			adm.id, adm.username, adm.credential_ciphertext, adm.revision, adm.updated_at,
			COALESCE(qry.id, ''), COALESCE(qry.username, ''), COALESCE(qry.credential_ciphertext, ''),
			COALESCE(qry.revision, 0), COALESCE(qry.updated_at, 0)
		FROM servers srv
		JOIN server_connections adm ON adm.server_id = srv.id AND adm.purpose = 'admin'
		LEFT JOIN server_connections qry ON qry.server_id = srv.id AND qry.purpose = 'query'
		WHERE srv.id = ? AND srv.retired_at IS NULL
	`, id)

	rec, err := scanServerRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ServerRecord{}, false, nil
	}
	if err != nil {
		return ServerRecord{}, false, err
	}
	return rec, true, nil
}

func (s *ServerStore) GetAny(ctx context.Context, id string) (ServerRecord, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT
			srv.id, srv.name, srv.host, srv.port, srv.maintenance_database,
			srv.tls_mode, COALESCE(srv.ca_ref, ''), COALESCE(srv.system_identifier, ''),
			COALESCE(srv.pg_version, ''), COALESCE(srv.probe_json, ''),
			srv.target_revision, srv.created_at, srv.updated_at,
			adm.id, adm.username, adm.credential_ciphertext, adm.revision, adm.updated_at,
			COALESCE(qry.id, ''), COALESCE(qry.username, ''), COALESCE(qry.credential_ciphertext, ''),
			COALESCE(qry.revision, 0), COALESCE(qry.updated_at, 0)
		FROM servers srv
		JOIN server_connections adm ON adm.server_id = srv.id AND adm.purpose = 'admin'
		LEFT JOIN server_connections qry ON qry.server_id = srv.id AND qry.purpose = 'query'
		WHERE srv.id = ?
	`, id)

	rec, err := scanServerRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ServerRecord{}, false, nil
	}
	if err != nil {
		return ServerRecord{}, false, err
	}
	return rec, true, nil
}

func (s *ServerStore) Create(ctx context.Context, rec ServerRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	createdMs := rec.CreatedAt.UnixMilli()
	updatedMs := rec.UpdatedAt.UnixMilli()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO servers (
			id, name, host, port, maintenance_database, tls_mode, ca_ref,
			system_identifier, pg_version, probe_json, target_revision, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		rec.ID, rec.Name, rec.Host, rec.Port, rec.MaintenanceDatabase,
		rec.TLSMode, nullableString(rec.CARef),
		nullableString(rec.SystemIdentifier), nullableString(rec.PGVersion),
		nullableString(rec.ProbeJSON), rec.TargetRevision, createdMs, updatedMs,
	)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO server_connections (id, server_id, purpose, username, credential_ciphertext, revision, updated_at)
		VALUES (?, ?, 'admin', ?, ?, ?, ?)
	`, rec.AdminConn.ID, rec.ID, rec.AdminConn.Username, rec.AdminConn.CredentialCiphertext, rec.AdminConn.Revision, updatedMs)
	if err != nil {
		return err
	}

	if rec.QueryConn != nil {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO server_connections (id, server_id, purpose, username, credential_ciphertext, revision, updated_at)
			VALUES (?, ?, 'query', ?, ?, ?, ?)
		`, rec.QueryConn.ID, rec.ID, rec.QueryConn.Username, rec.QueryConn.CredentialCiphertext, rec.QueryConn.Revision, updatedMs)
		if err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (s *ServerStore) Update(ctx context.Context, rec ServerRecord) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	updatedMs := rec.UpdatedAt.UnixMilli()
	changed, err := affected(tx.ExecContext(ctx, `
		UPDATE servers SET
			name = ?,
			tls_mode = ?,
			ca_ref = ?,
			system_identifier = ?,
			pg_version = ?,
			probe_json = ?,
			target_revision = ?,
			updated_at = ?
		WHERE id = ? AND retired_at IS NULL
	`,
		rec.Name, rec.TLSMode, nullableString(rec.CARef),
		nullableString(rec.SystemIdentifier), nullableString(rec.PGVersion),
		nullableString(rec.ProbeJSON), rec.TargetRevision, updatedMs, rec.ID,
	))
	if err != nil || !changed {
		return false, err
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE server_connections SET
			username = ?,
			credential_ciphertext = ?,
			revision = ?,
			updated_at = ?
		WHERE server_id = ? AND purpose = 'admin'
	`, rec.AdminConn.Username, rec.AdminConn.CredentialCiphertext, rec.AdminConn.Revision, updatedMs, rec.ID)
	if err != nil {
		return false, err
	}

	if rec.QueryConn != nil {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO server_connections (id, server_id, purpose, username, credential_ciphertext, revision, updated_at)
			VALUES (?, ?, 'query', ?, ?, ?, ?)
			ON CONFLICT (server_id, purpose) DO UPDATE SET
				username = excluded.username,
				credential_ciphertext = excluded.credential_ciphertext,
				revision = excluded.revision,
				updated_at = excluded.updated_at
		`, rec.QueryConn.ID, rec.ID, rec.QueryConn.Username, rec.QueryConn.CredentialCiphertext, rec.QueryConn.Revision, updatedMs)
		if err != nil {
			return false, err
		}
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM server_connections WHERE server_id = ? AND purpose = 'query'`, rec.ID)
		if err != nil {
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *ServerStore) UpdateProbeSnapshot(ctx context.Context, serverID, pgVersion, sysIdent, probeJSON string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE servers SET
			pg_version = COALESCE(?, pg_version),
			system_identifier = COALESCE(?, system_identifier),
			probe_json = ?,
			updated_at = ?
		WHERE id = ? AND retired_at IS NULL
	`, nullableString(pgVersion), nullableString(sysIdent), nullableString(probeJSON), now.UnixMilli(), serverID)
	return err
}

func (s *ServerStore) Retire(ctx context.Context, serverID string, now time.Time) (bool, error) {
	ms := now.UnixMilli()
	return affected(s.db.ExecContext(ctx, `
		UPDATE servers SET retired_at = ?, updated_at = ?
		WHERE id = ? AND retired_at IS NULL
	`, ms, ms, serverID))
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanServerRow(scanner rowScanner) (ServerRecord, error) {
	var rec ServerRecord
	var createdMs, updatedMs, admUpdatedMs, qryUpdatedMs int64
	var qryID, qryUser, qryCipher string
	var qryRev int

	err := scanner.Scan(
		&rec.ID, &rec.Name, &rec.Host, &rec.Port, &rec.MaintenanceDatabase,
		&rec.TLSMode, &rec.CARef, &rec.SystemIdentifier,
		&rec.PGVersion, &rec.ProbeJSON,
		&rec.TargetRevision, &createdMs, &updatedMs,
		&rec.AdminConn.ID, &rec.AdminConn.Username, &rec.AdminConn.CredentialCiphertext, &rec.AdminConn.Revision, &admUpdatedMs,
		&qryID, &qryUser, &qryCipher, &qryRev, &qryUpdatedMs,
	)
	if err != nil {
		return ServerRecord{}, err
	}

	rec.CreatedAt = time.UnixMilli(createdMs).UTC()
	rec.UpdatedAt = time.UnixMilli(updatedMs).UTC()
	rec.AdminConn.ServerID = rec.ID
	rec.AdminConn.Purpose = "admin"
	rec.AdminConn.UpdatedAt = time.UnixMilli(admUpdatedMs).UTC()

	if qryID != "" {
		rec.QueryConn = &ServerConnectionRecord{
			ID:                   qryID,
			ServerID:             rec.ID,
			Purpose:              "query",
			Username:             qryUser,
			CredentialCiphertext: qryCipher,
			Revision:             qryRev,
			UpdatedAt:            time.UnixMilli(qryUpdatedMs).UTC(),
		}
	}
	return rec, nil
}

func nullableString(val string) any {
	if val == "" {
		return nil
	}
	return val
}
