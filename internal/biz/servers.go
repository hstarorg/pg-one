package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
)

var (
	ErrServerNotFound    = errors.New("server not found")
	ErrConnectionFailed  = errors.New("postgresql connection check failed")
	ErrActiveJobsRunning = errors.New("server has active queued or running jobs")
)

type ProbeFailureError struct {
	Probe postgres.ProbeDiagnostic
}

func (e *ProbeFailureError) Error() string {
	if e.Probe.ErrorMessage != "" {
		return e.Probe.ErrorMessage
	}
	return ErrConnectionFailed.Error()
}

func (e *ProbeFailureError) Unwrap() error { return ErrConnectionFailed }

type PostgresProber interface {
	Probe(ctx context.Context, input postgres.ProbeInput) postgres.ProbeDiagnostic
}

type Server struct {
	ID                     string                    `json:"id"`
	Name                   string                    `json:"name"`
	Host                   string                    `json:"host"`
	Port                   int                       `json:"port"`
	MaintenanceDatabase    string                    `json:"maintenanceDatabase"`
	TLSMode                string                    `json:"tlsMode"`
	CACertRef              string                    `json:"caCertRef,omitempty"`
	AdminUsername          string                    `json:"adminUsername"`
	HasAdminPassword       bool                      `json:"hasAdminPassword"`
	QueryConnectionEnabled bool                      `json:"queryConnectionEnabled"`
	QueryUsername          string                    `json:"queryUsername,omitempty"`
	HasQueryPassword       bool                      `json:"hasQueryPassword,omitempty"`
	Probe                  *postgres.ProbeDiagnostic `json:"probe,omitempty"`
}

type ConnectionTestRequest struct {
	ServerID               string `json:"serverId,omitempty"`
	Host                   string `json:"host"`
	Port                   int    `json:"port"`
	MaintenanceDatabase    string `json:"maintenanceDatabase"`
	TLSMode                string `json:"tlsMode"`
	CACertRef              string `json:"caCertRef,omitempty"`
	AdminUsername          string `json:"adminUsername"`
	AdminPassword          string `json:"adminPassword,omitempty"`
	QueryConnectionEnabled bool   `json:"queryConnectionEnabled"`
	QueryUsername          string `json:"queryUsername,omitempty"`
	QueryPassword          string `json:"queryPassword,omitempty"`
}

type CreateServerRequest struct {
	Name                   string `json:"name"`
	Host                   string `json:"host"`
	Port                   int    `json:"port"`
	MaintenanceDatabase    string `json:"maintenanceDatabase"`
	TLSMode                string `json:"tlsMode"`
	CACertRef              string `json:"caCertRef,omitempty"`
	AdminUsername          string `json:"adminUsername"`
	AdminPassword          string `json:"adminPassword"`
	QueryConnectionEnabled bool   `json:"queryConnectionEnabled"`
	QueryUsername          string `json:"queryUsername,omitempty"`
	QueryPassword          string `json:"queryPassword,omitempty"`
}

type UpdateServerRequest struct {
	Name                   *string `json:"name,omitempty"`
	TLSMode                *string `json:"tlsMode,omitempty"`
	CACertRef              *string `json:"caCertRef,omitempty"`
	AdminUsername          *string `json:"adminUsername,omitempty"`
	AdminPassword          *string `json:"adminPassword,omitempty"`
	QueryConnectionEnabled *bool   `json:"queryConnectionEnabled,omitempty"`
	QueryUsername          *string `json:"queryUsername,omitempty"`
	QueryPassword          *string `json:"queryPassword,omitempty"`
}

type AuditEvent struct {
	ID        string `json:"id"`
	ActorType string `json:"actorType"`
	Actor     string `json:"actor"`
	Action    string `json:"action"`
	Outcome   string `json:"outcome"`
	Target    string `json:"target"`
	Detail    string `json:"detail"`
	CreatedAt string `json:"createdAt"`
}

type AuditEventPage struct {
	Events     []AuditEvent `json:"events"`
	HasMore    bool         `json:"hasMore"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

type ActiveJobCounter interface {
	CountActiveJobsByServer(ctx context.Context, serverID string) (int, error)
}

type PoolEvictor interface {
	EvictServer(serverID string)
}

type Servers struct {
	store       *data.ServerStore
	audit       *data.AuditStore
	jobCounter  ActiveJobCounter
	poolEvictor PoolEvictor
	prober      PostgresProber
	box         *secretbox.Box
}

func NewServers(store *data.ServerStore, audit *data.AuditStore, prober PostgresProber, box *secretbox.Box) *Servers {
	return &Servers{
		store:  store,
		audit:  audit,
		prober: prober,
		box:    box,
	}
}

func (s *Servers) SetActiveJobCounter(counter ActiveJobCounter) {
	s.jobCounter = counter
}

func (s *Servers) SetPoolEvictor(evictor PoolEvictor) {
	s.poolEvictor = evictor
}

func (s *Servers) List(ctx context.Context) ([]Server, error) {
	records, err := s.store.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Server, 0, len(records))
	for _, rec := range records {
		out = append(out, toServerDTO(rec))
	}
	return out, nil
}

type RetiredServer struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	RetiredAt string `json:"retiredAt"`
}

func (s *Servers) ListRetired(ctx context.Context) ([]RetiredServer, error) {
	records, err := s.store.ListRetired(ctx)
	if err != nil {
		return nil, err
	}
	servers := make([]RetiredServer, 0, len(records))
	for _, record := range records {
		servers = append(servers, RetiredServer{
			ID: record.ID, Name: record.Name, RetiredAt: record.RetiredAt.Format(time.RFC3339),
		})
	}
	return servers, nil
}

func (s *Servers) Get(ctx context.Context, serverID string) (Server, error) {
	rec, found, err := s.store.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return Server{}, err
	}
	if !found {
		return Server{}, ErrServerNotFound
	}
	return toServerDTO(rec), nil
}

func (s *Servers) TestConnection(ctx context.Context, req ConnectionTestRequest) (postgres.ProbeDiagnostic, error) {
	var existing *data.ServerRecord
	if id := strings.TrimSpace(req.ServerID); id != "" {
		rec, found, err := s.store.GetActive(ctx, id)
		if err != nil {
			return postgres.ProbeDiagnostic{}, err
		}
		if !found {
			return postgres.ProbeDiagnostic{}, ErrServerNotFound
		}
		existing = &rec
	}

	// Allow re-probing an existing server using its stored endpoint/credentials when fields are omitted
	if existing != nil {
		if strings.TrimSpace(req.Host) == "" {
			req.Host = existing.Host
		}
		if req.Port == 0 {
			req.Port = existing.Port
		}
		if strings.TrimSpace(req.MaintenanceDatabase) == "" {
			req.MaintenanceDatabase = existing.MaintenanceDatabase
		}
		if strings.TrimSpace(req.TLSMode) == "" {
			req.TLSMode = existing.TLSMode
			if strings.TrimSpace(req.CACertRef) == "" {
				req.CACertRef = existing.CARef
			}
		}
		if strings.TrimSpace(req.AdminUsername) == "" {
			req.AdminUsername = existing.AdminConn.Username
		}
		if req.AdminPassword == "" {
			if strings.TrimSpace(req.AdminUsername) != existing.AdminConn.Username {
				return postgres.ProbeDiagnostic{}, &FieldError{
					Field:   "adminPassword",
					Message: "Enter the password when testing a different admin role.",
				}
			}
			opened, err := s.openCredential(existing.ID, "admin", existing.AdminConn.CredentialCiphertext)
			if err != nil {
				return postgres.ProbeDiagnostic{}, err
			}
			req.AdminPassword = opened
		}
		if req.QueryConnectionEnabled {
			if existing.QueryConn == nil && req.QueryPassword == "" {
				return postgres.ProbeDiagnostic{}, &FieldError{
					Field:   "queryPassword",
					Message: "Enter the password when testing a newly enabled read-only query role.",
				}
			}
			if existing.QueryConn != nil {
				if strings.TrimSpace(req.QueryUsername) == "" {
					req.QueryUsername = existing.QueryConn.Username
				}
				if req.QueryPassword == "" {
					if strings.TrimSpace(req.QueryUsername) != existing.QueryConn.Username {
						return postgres.ProbeDiagnostic{}, &FieldError{
							Field:   "queryPassword",
							Message: "Enter the password when testing a different query role.",
						}
					}
					opened, err := s.openCredential(existing.ID, "query", existing.QueryConn.CredentialCiphertext)
					if err != nil {
						return postgres.ProbeDiagnostic{}, err
					}
					req.QueryPassword = opened
				}
			}
		}
	}

	probeInput, err := validateConnectionInput(
		req.Host,
		req.Port,
		req.MaintenanceDatabase,
		req.TLSMode,
		req.CACertRef,
		req.AdminUsername,
		req.AdminPassword,
		req.QueryConnectionEnabled,
		req.QueryUsername,
		req.QueryPassword,
	)
	if err != nil {
		return postgres.ProbeDiagnostic{}, err
	}

	result := s.prober.Probe(ctx, probeInput)

	// If this was an exact re-probe of an existing server's current endpoint, update its cached probe snapshot
	if existing != nil &&
		probeInput.Host == existing.Host &&
		probeInput.Port == existing.Port &&
		probeInput.MaintenanceDatabase == existing.MaintenanceDatabase &&
		probeInput.TLSMode == existing.TLSMode &&
		probeInput.AdminUsername == existing.AdminConn.Username {
		if rawProbe, mErr := json.Marshal(result); mErr == nil {
			_ = s.store.UpdateProbeSnapshot(ctx, existing.ID, result.PGVersion, result.SystemIdentifier, string(rawProbe), time.Now())
		}
	}

	return result, nil
}

func (s *Servers) Register(ctx context.Context, actor string, req CreateServerRequest) (Server, error) {
	name, err := validateServerName(req.Name)
	if err != nil {
		return Server{}, err
	}

	probeInput, err := validateConnectionInput(
		req.Host,
		req.Port,
		req.MaintenanceDatabase,
		req.TLSMode,
		req.CACertRef,
		req.AdminUsername,
		req.AdminPassword,
		req.QueryConnectionEnabled,
		req.QueryUsername,
		req.QueryPassword,
	)
	if err != nil {
		return Server{}, err
	}

	diag := s.prober.Probe(ctx, probeInput)
	if diag.Overall != "ok" {
		return Server{}, &ProbeFailureError{Probe: diag}
	}

	serverID, err := newEntityID("srv_")
	if err != nil {
		return Server{}, err
	}
	adminConnID, err := newEntityID("scn_")
	if err != nil {
		return Server{}, err
	}
	adminCipher, err := s.sealCredential(serverID, "admin", probeInput.AdminPassword)
	if err != nil {
		return Server{}, err
	}

	var queryConn *data.ServerConnectionRecord
	if probeInput.QueryConnectionEnabled {
		qryConnID, err := newEntityID("scn_")
		if err != nil {
			return Server{}, err
		}
		qryCipher, err := s.sealCredential(serverID, "query", probeInput.QueryPassword)
		if err != nil {
			return Server{}, err
		}
		queryConn = &data.ServerConnectionRecord{
			ID:                   qryConnID,
			ServerID:             serverID,
			Purpose:              "query",
			Username:             probeInput.QueryUsername,
			CredentialCiphertext: qryCipher,
			Revision:             1,
		}
	}

	probeBytes, err := json.Marshal(diag)
	if err != nil {
		return Server{}, err
	}

	now := time.Now().UTC()
	rec := data.ServerRecord{
		ID:                  serverID,
		Name:                name,
		Host:                probeInput.Host,
		Port:                probeInput.Port,
		MaintenanceDatabase: probeInput.MaintenanceDatabase,
		TLSMode:             probeInput.TLSMode,
		CARef:               probeInput.CARef,
		SystemIdentifier:    diag.SystemIdentifier,
		PGVersion:           diag.PGVersion,
		ProbeJSON:           string(probeBytes),
		TargetRevision:      1,
		CreatedAt:           now,
		UpdatedAt:           now,
		AdminConn: data.ServerConnectionRecord{
			ID:                   adminConnID,
			ServerID:             serverID,
			Purpose:              "admin",
			Username:             probeInput.AdminUsername,
			CredentialCiphertext: adminCipher,
			Revision:             1,
		},
		QueryConn: queryConn,
	}

	if err := s.store.Create(ctx, rec); err != nil {
		return Server{}, err
	}

	queryDetail := "query=unset"
	if rec.QueryConn != nil {
		queryDetail = fmt.Sprintf("query=%q", rec.QueryConn.Username)
	}
	s.recordAudit(ctx, rec, actor, "server.registered", "succeeded", fmt.Sprintf(
		"Registered PostgreSQL instance %s:%d/%s (tls=%s, admin=%q, %s)",
		rec.Host, rec.Port, rec.MaintenanceDatabase, rec.TLSMode, rec.AdminConn.Username, queryDetail,
	))

	return toServerDTO(rec), nil
}

func (s *Servers) Update(ctx context.Context, actor, serverID string, req UpdateServerRequest) (Server, error) {
	rec, found, err := s.store.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return Server{}, err
	}
	if !found {
		return Server{}, ErrServerNotFound
	}

	nextName := rec.Name
	if req.Name != nil {
		nextName, err = validateServerName(*req.Name)
		if err != nil {
			return Server{}, err
		}
	}

	nextTLS := rec.TLSMode
	if req.TLSMode != nil {
		nextTLS = strings.TrimSpace(*req.TLSMode)
	}

	nextCA := rec.CARef
	if req.CACertRef != nil {
		nextCA = strings.TrimSpace(*req.CACertRef)
	}
	if nextTLS != "verify-ca" && nextTLS != "verify-full" {
		nextCA = ""
	}

	nextAdminUser := rec.AdminConn.Username
	if req.AdminUsername != nil {
		nextAdminUser = strings.TrimSpace(*req.AdminUsername)
	}

	adminPassword, err := s.openCredential(rec.ID, "admin", rec.AdminConn.CredentialCiphertext)
	if err != nil {
		return Server{}, err
	}
	adminRotated := false
	if req.AdminPassword != nil && *req.AdminPassword != "" {
		adminPassword = *req.AdminPassword
		adminRotated = true
	}

	nextQueryEnabled := rec.QueryConn != nil
	if req.QueryConnectionEnabled != nil {
		nextQueryEnabled = *req.QueryConnectionEnabled
	}

	var nextQueryUser, queryPassword string
	queryRotated := false
	if nextQueryEnabled {
		if rec.QueryConn != nil {
			nextQueryUser = rec.QueryConn.Username
			queryPassword, err = s.openCredential(rec.ID, "query", rec.QueryConn.CredentialCiphertext)
			if err != nil {
				return Server{}, err
			}
		}
		if req.QueryUsername != nil {
			nextQueryUser = strings.TrimSpace(*req.QueryUsername)
		}
		if req.QueryPassword != nil && *req.QueryPassword != "" {
			queryPassword = *req.QueryPassword
			queryRotated = true
		}
		if rec.QueryConn == nil && queryPassword == "" {
			return Server{}, &FieldError{
				Field:   "queryPassword",
				Message: "Enter a password when enabling a new read-only query role.",
			}
		}
		if rec.QueryConn != nil && nextQueryUser != rec.QueryConn.Username && !queryRotated {
			return Server{}, &FieldError{
				Field:   "queryPassword",
				Message: "Enter the password for the new query role.",
			}
		}
	}

	if nextAdminUser != rec.AdminConn.Username && !adminRotated {
		return Server{}, &FieldError{
			Field:   "adminPassword",
			Message: "Enter the password when changing the admin connection role.",
		}
	}

	probeInput, err := validateConnectionInput(
		rec.Host,
		rec.Port,
		rec.MaintenanceDatabase,
		nextTLS,
		nextCA,
		nextAdminUser,
		adminPassword,
		nextQueryEnabled,
		nextQueryUser,
		queryPassword,
	)
	if err != nil {
		return Server{}, err
	}

	connectionChanged := nextTLS != rec.TLSMode ||
		nextCA != rec.CARef ||
		nextAdminUser != rec.AdminConn.Username ||
		adminRotated ||
		nextQueryEnabled != (rec.QueryConn != nil) ||
		(nextQueryEnabled && (rec.QueryConn == nil || nextQueryUser != rec.QueryConn.Username || queryRotated))

	prevName := rec.Name
	prevTLS := rec.TLSMode
	prevAdminUser := rec.AdminConn.Username
	prevQueryEnabled := rec.QueryConn != nil
	prevQueryUser := ""
	if rec.QueryConn != nil {
		prevQueryUser = rec.QueryConn.Username
	}

	if connectionChanged {
		diag := s.prober.Probe(ctx, probeInput)
		if diag.Overall != "ok" {
			s.recordAudit(ctx, rec, actor, "server.settings.update_failed", "failed", fmt.Sprintf(
				"Rejected connection update at %s stage: %s",
				strings.ToUpper(diag.ErrorStage), diag.ErrorMessage,
			))
			return Server{}, &ProbeFailureError{Probe: diag}
		}
		if diag.PGVersion != "" {
			rec.PGVersion = diag.PGVersion
		}
		if diag.SystemIdentifier != "" {
			if rec.SystemIdentifier != "" && rec.SystemIdentifier != diag.SystemIdentifier {
				rec.TargetRevision++
			}
			rec.SystemIdentifier = diag.SystemIdentifier
		}
		if rawProbe, mErr := json.Marshal(diag); mErr == nil {
			rec.ProbeJSON = string(rawProbe)
		}
	}

	if nextName != rec.Name || nextAdminUser != rec.AdminConn.Username {
		rec.TargetRevision++
	}
	rec.Name = nextName
	rec.TLSMode = probeInput.TLSMode
	rec.CARef = probeInput.CARef
	rec.UpdatedAt = time.Now().UTC()

	if nextAdminUser != rec.AdminConn.Username || adminRotated || nextTLS != rec.TLSMode || nextCA != rec.CARef {
		cipher, err := s.sealCredential(rec.ID, "admin", probeInput.AdminPassword)
		if err != nil {
			return Server{}, err
		}
		rec.AdminConn.Username = probeInput.AdminUsername
		rec.AdminConn.CredentialCiphertext = cipher
		rec.AdminConn.Revision++
	}

	if probeInput.QueryConnectionEnabled {
		qryCipher, err := s.sealCredential(rec.ID, "query", probeInput.QueryPassword)
		if err != nil {
			return Server{}, err
		}
		if rec.QueryConn == nil {
			qryID, err := newEntityID("scn_")
			if err != nil {
				return Server{}, err
			}
			rec.QueryConn = &data.ServerConnectionRecord{
				ID:                   qryID,
				ServerID:             rec.ID,
				Purpose:              "query",
				Username:             probeInput.QueryUsername,
				CredentialCiphertext: qryCipher,
				Revision:             1,
			}
		} else {
			if rec.QueryConn.Username != probeInput.QueryUsername || queryRotated || connectionChanged {
				rec.QueryConn.Revision++
			}
			rec.QueryConn.Username = probeInput.QueryUsername
			rec.QueryConn.CredentialCiphertext = qryCipher
		}
	} else {
		rec.QueryConn = nil
	}

	updated, err := s.store.Update(ctx, rec)
	if err != nil {
		return Server{}, err
	}
	if !updated {
		return Server{}, ErrServerNotFound
	}
	if s.poolEvictor != nil {
		s.poolEvictor.EvictServer(rec.ID)
	}

	var changes []string
	if rec.Name != prevName {
		changes = append(changes, fmt.Sprintf("renamed %q -> %q", prevName, rec.Name))
	}
	if rec.TLSMode != prevTLS {
		changes = append(changes, fmt.Sprintf("tls=%s", rec.TLSMode))
	}
	if rec.AdminConn.Username != prevAdminUser {
		changes = append(changes, fmt.Sprintf("admin role -> %q", rec.AdminConn.Username))
	} else if adminRotated {
		changes = append(changes, fmt.Sprintf("rotated admin secret (%s)", rec.AdminConn.Username))
	}
	if rec.QueryConn != nil {
		if !prevQueryEnabled {
			changes = append(changes, fmt.Sprintf("enabled query pool (%s)", rec.QueryConn.Username))
		} else if rec.QueryConn.Username != prevQueryUser {
			changes = append(changes, fmt.Sprintf("query role -> %q", rec.QueryConn.Username))
		} else if queryRotated {
			changes = append(changes, fmt.Sprintf("rotated query secret (%s)", rec.QueryConn.Username))
		}
	} else if prevQueryEnabled {
		changes = append(changes, "disabled dedicated query pool")
	}
	detail := "Updated server settings"
	if len(changes) > 0 {
		detail = "Updated settings: " + strings.Join(changes, ", ")
	}
	s.recordAudit(ctx, rec, actor, "server.settings.updated", "succeeded", detail)

	return toServerDTO(rec), nil
}

func (s *Servers) Retire(ctx context.Context, actor, serverID string) error {
	rec, found, err := s.store.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return err
	}
	if !found {
		return ErrServerNotFound
	}
	if s.jobCounter != nil {
		activeCount, err := s.jobCounter.CountActiveJobsByServer(ctx, rec.ID)
		if err != nil {
			return err
		}
		if activeCount > 0 {
			return ErrActiveJobsRunning
		}
	}
	retired, err := s.store.Retire(ctx, rec.ID, time.Now().UTC())
	if err != nil {
		return err
	}
	if !retired {
		return ErrServerNotFound
	}
	if s.poolEvictor != nil {
		s.poolEvictor.EvictServer(rec.ID)
	}
	s.recordAudit(ctx, rec, actor, "server.retired", "succeeded", fmt.Sprintf(
		"Retired PostgreSQL server connection %q (%s:%d/%s)",
		rec.Name, rec.Host, rec.Port, rec.MaintenanceDatabase,
	))
	return nil
}

func (s *Servers) ListAuditEvents(ctx context.Context, serverID string, limit int) ([]AuditEvent, error) {
	page, err := s.ListAuditEventsPage(ctx, serverID, data.AuditEventFilter{Limit: limit})
	if err != nil {
		return nil, err
	}
	return page.Events, nil
}

func (s *Servers) ListAuditEventsPage(
	ctx context.Context,
	serverID string,
	filter data.AuditEventFilter,
) (AuditEventPage, error) {
	rec, found, err := s.store.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return AuditEventPage{}, err
	}
	if !found {
		return AuditEventPage{}, ErrServerNotFound
	}
	if s.audit == nil {
		return AuditEventPage{Events: []AuditEvent{}}, nil
	}
	page, err := s.audit.ListByServerPage(ctx, rec.ID, filter)
	if err != nil {
		return AuditEventPage{}, err
	}
	out := make([]AuditEvent, 0, len(page.Events))
	for _, item := range page.Events {
		out = append(out, AuditEvent{
			ID:        item.ID,
			ActorType: item.ActorType,
			Actor:     item.ActorName,
			Action:    item.Action,
			Outcome:   item.Outcome,
			Target:    item.Target,
			Detail:    item.Detail,
			CreatedAt: item.CreatedAt.Format(time.RFC3339),
		})
	}
	return AuditEventPage{
		Events:     out,
		HasMore:    page.HasMore,
		NextCursor: page.NextCursor,
	}, nil
}

func (s *Servers) recordAudit(ctx context.Context, rec data.ServerRecord, actor, action, outcome, detail string) {
	if s.audit == nil {
		return
	}
	snap, _ := json.Marshal(map[string]any{
		"serverId":       rec.ID,
		"serverName":     rec.Name,
		"targetRevision": rec.TargetRevision,
	})
	_, _ = s.audit.Append(ctx, data.AuditEventRecord{
		ServerID:       rec.ID,
		ActorType:      "admin",
		ActorName:      actor,
		Action:         action,
		Outcome:        outcome,
		Target:         rec.Name,
		TargetSnapshot: string(snap),
		Detail:         detail,
	})
}

func (s *Servers) sealCredential(serverID, purpose, plaintext string) (string, error) {
	return s.box.Seal(plaintext, serverID+":"+purpose)
}

func (s *Servers) openCredential(serverID, purpose, ciphertext string) (string, error) {
	return s.box.Open(ciphertext, serverID+":"+purpose)
}

func validateServerName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	runes := utf8.RuneCountInString(name)
	if runes < 1 || runes > 64 {
		return "", &FieldError{Field: "name", Message: "Enter a server display name between 1 and 64 characters."}
	}
	return name, nil
}

func validateConnectionInput(
	rawHost string,
	port int,
	rawMaintDB, rawTLS, rawCA string,
	rawAdminUser, adminPass string,
	queryEnabled bool,
	rawQueryUser, queryPass string,
) (postgres.ProbeInput, error) {
	host := strings.TrimSpace(rawHost)
	if host == "" || len(host) > 255 || strings.ContainsAny(host, " \t\r\n/@") {
		return postgres.ProbeInput{}, &FieldError{Field: "host", Message: "Enter a valid PostgreSQL host or IP address."}
	}
	if parsedIP := net.ParseIP(strings.Trim(host, "[]")); parsedIP != nil {
		if postgres.IsBlockedTargetIP(parsedIP) {
			return postgres.ProbeInput{}, &FieldError{
				Field:   "host",
				Message: "Link-local, multicast, and unspecified IP addresses are not permitted.",
			}
		}
	}
	if port < 1 || port > 65535 {
		return postgres.ProbeInput{}, &FieldError{Field: "port", Message: "Enter a valid TCP port between 1 and 65535."}
	}
	maintDB := strings.TrimSpace(rawMaintDB)
	if maintDB == "" || len(maintDB) > 63 {
		return postgres.ProbeInput{}, &FieldError{Field: "maintenanceDatabase", Message: "Enter a maintenance database name (1–63 bytes)."}
	}

	tlsMode := strings.TrimSpace(rawTLS)
	switch tlsMode {
	case "disable", "prefer", "require", "verify-ca", "verify-full":
	default:
		return postgres.ProbeInput{}, &FieldError{Field: "tlsMode", Message: "Choose a supported PostgreSQL TLS mode."}
	}

	caRef := strings.TrimSpace(rawCA)
	if tlsMode != "verify-ca" && tlsMode != "verify-full" {
		caRef = ""
	} else if caRef != "" {
		validatedCA, caErr := validateCACertRefPath(caRef)
		if caErr != nil {
			return postgres.ProbeInput{}, caErr
		}
		caRef = validatedCA
	}

	adminUser := strings.TrimSpace(rawAdminUser)
	if adminUser == "" || len(adminUser) > 63 {
		return postgres.ProbeInput{}, &FieldError{Field: "adminUsername", Message: "Enter an admin connection role (1–63 bytes)."}
	}
	if adminPass == "" || len(adminPass) > 1024 {
		return postgres.ProbeInput{}, &FieldError{Field: "adminPassword", Message: "Enter the password for the admin connection role."}
	}

	var queryUser string
	if queryEnabled {
		queryUser = strings.TrimSpace(rawQueryUser)
		if queryUser == "" || len(queryUser) > 63 {
			return postgres.ProbeInput{}, &FieldError{Field: "queryUsername", Message: "Enter a read-only query role (1–63 bytes)."}
		}
		if queryUser == adminUser {
			return postgres.ProbeInput{}, &FieldError{
				Field:   "queryUsername",
				Message: "Use a separate low-privilege role for the query connection instead of the admin role.",
			}
		}
		if queryPass == "" || len(queryPass) > 1024 {
			return postgres.ProbeInput{}, &FieldError{Field: "queryPassword", Message: "Enter the password for the query connection role."}
		}
	} else {
		queryPass = ""
	}

	return postgres.ProbeInput{
		Host:                   host,
		Port:                   port,
		MaintenanceDatabase:    maintDB,
		TLSMode:                tlsMode,
		CARef:                  caRef,
		AdminUsername:          adminUser,
		AdminPassword:          adminPass,
		QueryConnectionEnabled: queryEnabled,
		QueryUsername:          queryUser,
		QueryPassword:          queryPass,
	}, nil
}

func validateCACertRefPath(rawCA string) (string, error) {
	if len(rawCA) > 512 {
		return "", &FieldError{Field: "caCertRef", Message: "CA certificate path must be at most 512 bytes."}
	}
	for _, r := range rawCA {
		if r < 0x20 || r == 0x7f {
			return "", &FieldError{Field: "caCertRef", Message: "CA certificate path contains invalid control characters."}
		}
	}
	for _, seg := range strings.FieldsFunc(filepath.ToSlash(rawCA), func(r rune) bool { return r == '/' }) {
		if seg == ".." {
			return "", &FieldError{Field: "caCertRef", Message: "CA certificate path must not contain '..' traversal segments."}
		}
	}
	cleaned := filepath.Clean(rawCA)
	slashPath := filepath.ToSlash(cleaned)
	for _, blockedPrefix := range []string{"/dev/", "/proc/", "/sys/"} {
		if strings.HasPrefix(slashPath, blockedPrefix) || slashPath == strings.TrimSuffix(blockedPrefix, "/") {
			return "", &FieldError{Field: "caCertRef", Message: "CA certificate path must point to a regular PEM file."}
		}
	}
	if certsDir := strings.TrimSpace(os.Getenv("PGONE_CERTS_DIR")); certsDir != "" {
		baseAbs, err := filepath.Abs(certsDir)
		if err != nil {
			return "", &FieldError{Field: "caCertRef", Message: "Configured PGONE_CERTS_DIR is invalid."}
		}
		if resolvedBase, rErr := filepath.EvalSymlinks(baseAbs); rErr == nil {
			baseAbs = resolvedBase
		}
		targetPath := cleaned
		if !filepath.IsAbs(targetPath) {
			targetPath = filepath.Join(baseAbs, targetPath)
		}
		targetAbs, err := filepath.Abs(targetPath)
		if err != nil {
			return "", &FieldError{Field: "caCertRef", Message: "Invalid CA certificate path."}
		}
		if resolvedTarget, rErr := filepath.EvalSymlinks(targetAbs); rErr == nil {
			targetAbs = resolvedTarget
		}
		rel, err := filepath.Rel(baseAbs, targetAbs)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", &FieldError{
				Field:   "caCertRef",
				Message: "CA certificate path must reside within PGONE_CERTS_DIR.",
			}
		}
		return targetAbs, nil
	}
	return cleaned, nil
}

func toServerDTO(rec data.ServerRecord) Server {
	dto := Server{
		ID:                     rec.ID,
		Name:                   rec.Name,
		Host:                   rec.Host,
		Port:                   rec.Port,
		MaintenanceDatabase:    rec.MaintenanceDatabase,
		TLSMode:                rec.TLSMode,
		CACertRef:              rec.CARef,
		AdminUsername:          rec.AdminConn.Username,
		HasAdminPassword:       rec.AdminConn.CredentialCiphertext != "",
		QueryConnectionEnabled: rec.QueryConn != nil,
	}
	if rec.QueryConn != nil {
		dto.QueryUsername = rec.QueryConn.Username
		dto.HasQueryPassword = rec.QueryConn.CredentialCiphertext != ""
	}
	if rec.ProbeJSON != "" {
		var diag postgres.ProbeDiagnostic
		if err := json.Unmarshal([]byte(rec.ProbeJSON), &diag); err == nil {
			dto.Probe = &diag
		}
	}
	return dto
}

func newEntityID(prefix string) (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return prefix + hex.EncodeToString(buf), nil
}
