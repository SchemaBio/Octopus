package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/secure"
	"github.com/SchemaBio/Octopus/pkg/ai/ssrf"
	"github.com/SchemaBio/Octopus/pkg/llm"
)

// SQLStore implements Store over either PostgreSQL (ai_* tables, $N placeholders)
// or SQLite (SepiLens v2 SEP2 schema, ? placeholders) with AES-256-GCM AEAD encryption.
type SQLStore struct {
	db      *sql.DB
	dialect Dialect
	prefix  string
	cipher  *secure.Cipher
	ownDB   bool
}

// NewSQLStore constructs a SQLStore around an existing *sql.DB handle.
func NewSQLStore(db *sql.DB, dialect Dialect, tablePrefix string, cipher *secure.Cipher, ownDB bool) *SQLStore {
	if dialect == "" {
		dialect = DialectPostgres
	}
	return &SQLStore{
		db:      db,
		dialect: dialect,
		prefix:  tablePrefix,
		cipher:  cipher,
		ownDB:   ownDB,
	}
}

// DB exposes the underlying *sql.DB for advanced migrations or inspections.
func (s *SQLStore) DB() *sql.DB { return s.db }

// Dialect returns the active SQL dialect.
func (s *SQLStore) Dialect() Dialect { return s.dialect }

func (s *SQLStore) tbl(name string) string { return s.prefix + name }

func (s *SQLStore) rebind(query string) string {
	if s.dialect != DialectPostgres {
		return query
	}
	var sb strings.Builder
	sb.Grow(len(query) + 16)
	arg := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			sb.WriteByte('$')
			sb.WriteString(strconv.Itoa(arg))
			arg++
		} else {
			sb.WriteByte(query[i])
		}
	}
	return sb.String()
}

func (s *SQLStore) Ping(ctx context.Context) error {
	if s.db == nil {
		return errors.New("database unavailable")
	}
	return s.db.PingContext(ctx)
}

func (s *SQLStore) Close() error {
	if s.ownDB && s.db != nil {
		return s.db.Close()
	}
	return nil
}

// Migrate idempotently creates all required tables and indexes for the configured dialect.
func (s *SQLStore) Migrate(ctx context.Context) error {
	if s.db == nil {
		return errors.New("database unavailable")
	}
	autoPK := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if s.dialect == DialectPostgres {
		autoPK = "BIGSERIAL PRIMARY KEY"
	}
	tJobs := s.tbl("jobs")
	tEvents := s.tbl("job_events")
	tReviews := s.tbl("reviews")
	tSnaps := s.tbl("evidence_snapshots")
	tWork := s.tbl("work_inputs")
	tProfiles := s.tbl("provider_profiles")
	tDeleted := s.tbl("profile_deleted")
	tAudit := s.tbl("audit_versions")
	tEnc := s.tbl("encryption_state")

	stmts := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			job_id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL,
			engine_id TEXT NOT NULL,
			status TEXT NOT NULL,
			result_kind TEXT NOT NULL,
			request_hash TEXT NOT NULL,
			idempotency_key TEXT,
			stage TEXT NOT NULL DEFAULT '',
			progress INTEGER NOT NULL DEFAULT 0,
			result_json TEXT,
			error_json TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`, tJobs),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS idx_%s_tenant_created ON %s(tenant_id, created_at)`, tJobs, tJobs),
		fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS idx_%s_unique_idempotency ON %s(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL AND idempotency_key <> ''`, tJobs, tJobs),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id %s,
			job_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			stage TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`, tEvents, autoPK),
		fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS idx_%s_unique_seq ON %s(job_id, seq)`, tEvents, tEvents),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id %s,
			evaluation_id TEXT NOT NULL,
			tenant_id TEXT NOT NULL,
			reviewer_id TEXT NOT NULL,
			decision TEXT NOT NULL,
			reason TEXT NOT NULL,
			human_override INTEGER NOT NULL DEFAULT 0,
			reviewed_classification TEXT,
			result_version INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL
		)`, tReviews, autoPK),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS idx_%s_eval_tenant ON %s(evaluation_id, tenant_id)`, tReviews, tReviews),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			snapshot_id TEXT PRIMARY KEY,
			evaluation_id TEXT NOT NULL,
			tenant_id TEXT NOT NULL,
			hash TEXT NOT NULL,
			sources_json TEXT NOT NULL,
			items_json TEXT NOT NULL,
			provenance_json TEXT NOT NULL,
			extensions_json TEXT,
			legacy_unverified INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		)`, tSnaps),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS idx_%s_eval_tenant ON %s(evaluation_id, tenant_id)`, tSnaps, tSnaps),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			job_id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL,
			payload TEXT NOT NULL,
			owner TEXT,
			lease_until TEXT,
			external_started INTEGER NOT NULL DEFAULT 0
		)`, tWork),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			tenant_id TEXT NOT NULL,
			profile_id TEXT NOT NULL,
			version INTEGER NOT NULL,
			config TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, profile_id, version)
		)`, tProfiles),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			tenant_id TEXT NOT NULL,
			profile_id TEXT NOT NULL,
			PRIMARY KEY (tenant_id, profile_id)
		)`, tDeleted),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			tenant_id TEXT NOT NULL,
			evaluation_id TEXT NOT NULL,
			version INTEGER NOT NULL,
			payload TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (tenant_id, evaluation_id, version)
		)`, tAudit),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			sentinel TEXT NOT NULL
		)`, tEnc),
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate ai store: %w", err)
		}
	}
	return nil
}

// InitializeEncryption verifies the database sentinel against s.cipher or seals
// the initial sentinel on a brand-new database.
func (s *SQLStore) InitializeEncryption(ctx context.Context) error {
	if s.cipher == nil {
		return errors.New("encryption cipher is required")
	}
	var enc string
	err := s.db.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT sentinel FROM %s WHERE id = 1`, s.tbl("encryption_state")))).Scan(&enc)
	if err == nil {
		plain, decErr := s.cipher.Open(enc, secure.DefaultSentinelBinding)
		if decErr != nil || plain != secure.DefaultSentinelPlain {
			return errors.New("master key does not match database")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := s.reencrypt(ctx, s.cipher, s.cipher, true); err != nil {
		return err
	}
	enc, err = s.cipher.Seal(secure.DefaultSentinelPlain, secure.DefaultSentinelBinding)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, s.rebind(fmt.Sprintf(`INSERT INTO %s (id, sentinel) VALUES (1, ?)`, s.tbl("encryption_state"))), enc)
	return err
}

// RotateKey atomically re-encrypts all sensitive columns and the sentinel under newCipher.
func (s *SQLStore) RotateKey(ctx context.Context, oldCipher, newCipher *secure.Cipher) error {
	if oldCipher == nil || newCipher == nil {
		return errors.New("old and new ciphers are required")
	}
	if err := s.reencrypt(ctx, oldCipher, newCipher, false); err != nil {
		return err
	}
	s.cipher = newCipher
	return nil
}

func (s *SQLStore) reencrypt(ctx context.Context, oldCipher, newCipher *secure.Cipher, allowLegacy bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	type spec struct {
		table   string
		keys    []string
		fields  []string
		binding func([]string, int) string
	}
	specs := []spec{
		{s.tbl("jobs"), []string{"tenant_id", "job_id"}, []string{"result_json", "error_json"}, func(k []string, i int) string {
			return k[0] + ":" + k[1] + ":" + []string{"result", "error"}[i]
		}},
		{s.tbl("work_inputs"), []string{"tenant_id", "job_id"}, []string{"payload"}, func(k []string, _ int) string {
			return k[0] + ":" + k[1] + ":input"
		}},
		{s.tbl("reviews"), []string{"tenant_id", "evaluation_id", "id"}, []string{"reason"}, func(k []string, _ int) string {
			return k[0] + ":" + k[1] + ":review"
		}},
		{s.tbl("evidence_snapshots"), []string{"tenant_id", "snapshot_id"}, []string{"sources_json", "items_json", "provenance_json", "extensions_json"}, func(k []string, i int) string {
			return k[0] + ":" + k[1] + ":" + []string{"sources", "items", "provenance", "extensions"}[i]
		}},
		{s.tbl("provider_profiles"), []string{"tenant_id", "profile_id", "version"}, []string{"config"}, func(k []string, _ int) string {
			return k[0] + ":" + k[1] + ":profile"
		}},
		{s.tbl("audit_versions"), []string{"tenant_id", "evaluation_id", "version"}, []string{"payload"}, func(k []string, _ int) string {
			return k[0] + ":" + k[1] + ":result"
		}},
	}

	for _, sp := range specs {
		fields := append(append([]string(nil), sp.keys...), sp.fields...)
		coalesced := make([]string, len(fields))
		for i, f := range fields {
			coalesced[i] = "COALESCE(CAST(" + f + " AS TEXT), '')"
		}
		rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(coalesced, ",")+" FROM "+sp.table)
		if err != nil {
			return err
		}
		var records [][]string
		for rows.Next() {
			v := make([]string, len(fields))
			dest := make([]any, len(v))
			for i := range v {
				dest[i] = &v[i]
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				return err
			}
			records = append(records, v)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, v := range records {
			var sets, where []string
			var args []any
			for i, f := range sp.fields {
				val := v[len(sp.keys)+i]
				if val == "" {
					continue
				}
				binding := sp.binding(v[:len(sp.keys)], i)
				if strings.HasPrefix(val, secure.Prefix) {
					plain, err := oldCipher.Open(val, binding)
					if err != nil {
						return err
					}
					val = plain
				} else if !allowLegacy {
					return errors.New("unencrypted legacy data encountered")
				}
				sealed, err := newCipher.Seal(val, binding)
				if err != nil {
					return err
				}
				sets = append(sets, f+"=?")
				args = append(args, sealed)
			}
			if len(sets) == 0 {
				continue
			}
			for i, k := range sp.keys {
				where = append(where, "CAST("+k+" AS TEXT)=?")
				args = append(args, v[i])
			}
			q := s.rebind("UPDATE " + sp.table + " SET " + strings.Join(sets, ",") + " WHERE " + strings.Join(where, " AND "))
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
		}
	}

	var sentinel string
	err = tx.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT sentinel FROM %s WHERE id = 1`, s.tbl("encryption_state")))).Scan(&sentinel)
	if err == nil {
		plain, err := oldCipher.Open(sentinel, secure.DefaultSentinelBinding)
		if err != nil {
			return err
		}
		enc, err := newCipher.Seal(plain, secure.DefaultSentinelBinding)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`UPDATE %s SET sentinel = ? WHERE id = 1`, s.tbl("encryption_state"))), enc); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return tx.Commit()
}

func (s *SQLStore) seal(plain, binding string) (string, error) {
	if s.cipher == nil {
		return "", errors.New("encryption cipher is required")
	}
	return s.cipher.Seal(plain, binding)
}

func (s *SQLStore) open(enc, binding string) (string, error) {
	if s.cipher == nil {
		return "", errors.New("encryption cipher is required")
	}
	return s.cipher.Open(enc, binding)
}

func (s *SQLStore) CreateJob(ctx context.Context, j Job) error {
	now := time.Now().UTC()
	if j.CreatedAt.IsZero() {
		j.CreatedAt = now
	}
	if j.UpdatedAt.IsZero() {
		j.UpdatedAt = now
	}
	var err error
	if j.ResultJSON != "" {
		if j.ResultJSON, err = s.seal(j.ResultJSON, j.TenantID+":"+j.JobID+":result"); err != nil {
			return err
		}
	}
	if j.ErrorJSON != "" {
		if j.ErrorJSON, err = s.seal(j.ErrorJSON, j.TenantID+":"+j.JobID+":error"); err != nil {
			return err
		}
	}
	q := s.rebind(fmt.Sprintf(`INSERT INTO %s (
		job_id, tenant_id, engine_id, status, result_kind, request_hash,
		idempotency_key, stage, progress, result_json, error_json, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, s.tbl("jobs")))
	_, err = s.db.ExecContext(ctx, q,
		j.JobID, j.TenantID, j.EngineID, string(j.Status), j.ResultKind, j.RequestHash,
		nullStr(j.IdempotencyKey), j.Stage, j.Progress, nullStr(j.ResultJSON),
		nullStr(j.ErrorJSON), j.CreatedAt.Format(time.RFC3339Nano), j.UpdatedAt.Format(time.RFC3339Nano),
	)
	return err
}

func (s *SQLStore) decryptJob(j Job) (Job, error) {
	var err error
	if j.ResultJSON != "" {
		if j.ResultJSON, err = s.open(j.ResultJSON, j.TenantID+":"+j.JobID+":result"); err != nil {
			return j, err
		}
	}
	if j.ErrorJSON != "" {
		if j.ErrorJSON, err = s.open(j.ErrorJSON, j.TenantID+":"+j.JobID+":error"); err != nil {
			return j, err
		}
	}
	return j, nil
}

func (s *SQLStore) GetJob(ctx context.Context, tenantID, jobID string) (Job, error) {
	q := s.rebind(fmt.Sprintf(`SELECT job_id, tenant_id, engine_id, status, result_kind, request_hash,
		COALESCE(idempotency_key, ''), stage, progress, COALESCE(result_json, ''),
		COALESCE(error_json, ''), created_at, updated_at
		FROM %s WHERE tenant_id = ? AND job_id = ?`, s.tbl("jobs")))
	var j Job
	var statusStr, createdStr, updatedStr string
	err := s.db.QueryRowContext(ctx, q, tenantID, jobID).Scan(
		&j.JobID, &j.TenantID, &j.EngineID, &statusStr, &j.ResultKind, &j.RequestHash,
		&j.IdempotencyKey, &j.Stage, &j.Progress, &j.ResultJSON, &j.ErrorJSON,
		&createdStr, &updatedStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, err
	}
	j.Status = JobStatus(statusStr)
	j.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	j.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return s.decryptJob(j)
}

func (s *SQLStore) FindByIdempotency(ctx context.Context, tenantID, idempotencyKey string) (*Job, error) {
	if idempotencyKey == "" {
		return nil, nil
	}
	hashed := hashIdempotencyKey(idempotencyKey)
	q := s.rebind(fmt.Sprintf(`SELECT job_id, tenant_id, engine_id, status, result_kind, request_hash,
		COALESCE(idempotency_key, ''), stage, progress, COALESCE(result_json, ''),
		COALESCE(error_json, ''), created_at, updated_at
		FROM %s WHERE tenant_id = ? AND (idempotency_key = ? OR idempotency_key = ?)`, s.tbl("jobs")))
	var j Job
	var statusStr, createdStr, updatedStr string
	err := s.db.QueryRowContext(ctx, q, tenantID, hashed, idempotencyKey).Scan(
		&j.JobID, &j.TenantID, &j.EngineID, &statusStr, &j.ResultKind, &j.RequestHash,
		&j.IdempotencyKey, &j.Stage, &j.Progress, &j.ResultJSON, &j.ErrorJSON,
		&createdStr, &updatedStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.Status = JobStatus(statusStr)
	j.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	j.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	j, err = s.decryptJob(j)
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *SQLStore) UpdateJobStatus(ctx context.Context, jobID string, status JobStatus, stage string, progress int, resultJSON, errorJSON *string) error {
	var tenant string
	if err := s.db.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT tenant_id FROM %s WHERE job_id = ?`, s.tbl("jobs"))), jobID).Scan(&tenant); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrJobNotFound
		}
		return err
	}
	var encRes, encErr *string
	if resultJSON != nil {
		v, err := s.seal(*resultJSON, tenant+":"+jobID+":result")
		if err != nil {
			return err
		}
		encRes = &v
	}
	if errorJSON != nil {
		v, err := s.seal(*errorJSON, tenant+":"+jobID+":error")
		if err != nil {
			return err
		}
		encErr = &v
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	q := s.rebind(fmt.Sprintf(`UPDATE %s SET status = ?, stage = ?, progress = ?,
		result_json = COALESCE(?, result_json),
		error_json = COALESCE(?, error_json),
		updated_at = ?
		WHERE job_id = ? AND status IN ('queued','running')`, s.tbl("jobs")))
	res, err := s.db.ExecContext(ctx, q, string(status), stage, progress, encRes, encErr, now, jobID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrJobNotFound
	}
	return nil
}

func (s *SQLStore) AppendEvent(ctx context.Context, jobID, stage, payloadJSON string) (JobEvent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return JobEvent{}, err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	var nextSeq int
	if err := tx.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT COALESCE(MAX(seq), 0) + 1 FROM %s WHERE job_id = ?`, s.tbl("job_events"))), jobID).Scan(&nextSeq); err != nil {
		return JobEvent{}, err
	}
	var id int64
	if s.dialect == DialectPostgres {
		q := s.rebind(fmt.Sprintf(`INSERT INTO %s (job_id, seq, stage, payload_json, created_at) VALUES (?, ?, ?, ?, ?) RETURNING id`, s.tbl("job_events")))
		if err := tx.QueryRowContext(ctx, q, jobID, nextSeq, stage, payloadJSON, now.Format(time.RFC3339Nano)).Scan(&id); err != nil {
			return JobEvent{}, err
		}
	} else {
		q := fmt.Sprintf(`INSERT INTO %s (job_id, seq, stage, payload_json, created_at) VALUES (?, ?, ?, ?, ?)`, s.tbl("job_events"))
		res, err := tx.ExecContext(ctx, q, jobID, nextSeq, stage, payloadJSON, now.Format(time.RFC3339Nano))
		if err != nil {
			return JobEvent{}, err
		}
		id, _ = res.LastInsertId()
	}
	if err := tx.Commit(); err != nil {
		return JobEvent{}, err
	}
	return JobEvent{
		ID:          id,
		JobID:       jobID,
		Seq:         nextSeq,
		Stage:       stage,
		PayloadJSON: payloadJSON,
		CreatedAt:   now,
	}, nil
}

func (s *SQLStore) GetEvents(ctx context.Context, jobID string, afterSeq int) ([]JobEvent, error) {
	q := s.rebind(fmt.Sprintf(`SELECT id, job_id, seq, stage, payload_json, created_at
		FROM %s WHERE job_id = ? AND seq > ? ORDER BY seq ASC`, s.tbl("job_events")))
	rows, err := s.db.QueryContext(ctx, q, jobID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobEvent
	for rows.Next() {
		var ev JobEvent
		var createdStr string
		if err := rows.Scan(&ev.ID, &ev.JobID, &ev.Seq, &ev.Stage, &ev.PayloadJSON, &createdStr); err != nil {
			return nil, err
		}
		ev.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *SQLStore) CancelJob(ctx context.Context, tenantID, jobID string) error {
	j, err := s.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return err
	}
	if j.Status == StatusSucceeded || j.Status == StatusFailed || j.Status == StatusCancelled {
		return ErrJobAlreadyFinished
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	q := s.rebind(fmt.Sprintf(`UPDATE %s SET status = ?, stage = 'cancelled', updated_at = ? WHERE tenant_id = ? AND job_id = ? AND status IN ('queued','running')`, s.tbl("jobs")))
	res, err := s.db.ExecContext(ctx, q, string(StatusCancelled), now, tenantID, jobID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrJobAlreadyFinished
	}
	return nil
}

func (s *SQLStore) AddReview(ctx context.Context, r ReviewRecord) error {
	now := time.Now().UTC()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	if r.ResultVersion == 0 {
		r.ResultVersion = 1
	}
	encReason, err := s.seal(r.Reason, r.TenantID+":"+r.EvaluationID+":review")
	if err != nil {
		return err
	}
	overrideInt := 0
	if r.HumanOverride {
		overrideInt = 1
	}
	expected := ""
	if !r.ExpectedUpdatedAt.IsZero() {
		expected = r.ExpectedUpdatedAt.Format(time.RFC3339Nano)
	}
	q := s.rebind(fmt.Sprintf(`INSERT INTO %s (
		evaluation_id, tenant_id, reviewer_id, decision, reason,
		human_override, reviewed_classification, created_at, result_version
	) SELECT ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE ? = '' OR EXISTS (
		SELECT 1 FROM %s WHERE tenant_id = ? AND job_id = ? AND status = 'succeeded' AND updated_at = ?
	)`, s.tbl("reviews"), s.tbl("jobs")))
	res, err := s.db.ExecContext(ctx, q,
		r.EvaluationID, r.TenantID, r.ReviewerID, r.Decision, encReason,
		overrideInt, nullStr(r.ReviewedClassification), r.CreatedAt.Format(time.RFC3339Nano), r.ResultVersion,
		expected, r.TenantID, r.EvaluationID, expected,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrJobAlreadyFinished
	}
	return nil
}

func (s *SQLStore) GetReviews(ctx context.Context, tenantID, evaluationID string) ([]ReviewRecord, error) {
	q := s.rebind(fmt.Sprintf(`SELECT id, evaluation_id, tenant_id, reviewer_id, decision, reason,
		human_override, COALESCE(reviewed_classification, ''), created_at, result_version
		FROM %s WHERE tenant_id = ? AND evaluation_id = ? ORDER BY id ASC`, s.tbl("reviews")))
	rows, err := s.db.QueryContext(ctx, q, tenantID, evaluationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewRecord
	for rows.Next() {
		var r ReviewRecord
		var overrideInt int
		var createdStr string
		if err := rows.Scan(&r.ID, &r.EvaluationID, &r.TenantID, &r.ReviewerID, &r.Decision, &r.Reason, &overrideInt, &r.ReviewedClassification, &createdStr, &r.ResultVersion); err != nil {
			return nil, err
		}
		r.Reason, err = s.open(r.Reason, tenantID+":"+evaluationID+":review")
		if err != nil {
			return nil, err
		}
		r.HumanOverride = overrideInt == 1
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLStore) SaveAuditVersion(ctx context.Context, v AuditVersion) error {
	now := v.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	enc, err := s.seal(v.Payload, v.TenantID+":"+v.EvaluationID+":result")
	if err != nil {
		return err
	}
	q := s.rebind(fmt.Sprintf(`INSERT INTO %s (tenant_id, evaluation_id, version, payload, created_at) VALUES (?, ?, ?, ?, ?)`, s.tbl("audit_versions")))
	_, err = s.db.ExecContext(ctx, q, v.TenantID, v.EvaluationID, v.Version, enc, now.Format(time.RFC3339Nano))
	return err
}

func (s *SQLStore) GetAuditVersions(ctx context.Context, tenantID, evaluationID string) ([]AuditVersion, error) {
	q := s.rebind(fmt.Sprintf(`SELECT tenant_id, evaluation_id, version, payload, created_at
		FROM %s WHERE tenant_id = ? AND evaluation_id = ? ORDER BY version ASC`, s.tbl("audit_versions")))
	rows, err := s.db.QueryContext(ctx, q, tenantID, evaluationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditVersion
	for rows.Next() {
		var v AuditVersion
		var enc, createdStr string
		if err := rows.Scan(&v.TenantID, &v.EvaluationID, &v.Version, &enc, &createdStr); err != nil {
			return nil, err
		}
		v.Payload, err = s.open(enc, tenantID+":"+evaluationID+":result")
		if err != nil {
			return nil, err
		}
		v.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		out = append(out, v)
	}
	return out, rows.Err()
}

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *SQLStore) saveSnapshotExec(ctx context.Context, exec sqlExecutor, snapshot evidence.EvidenceSnapshot) error {
	h, err := evidence.SnapshotHash(snapshot)
	if err != nil || h != snapshot.Hash {
		return errors.New("evidence snapshot hash mismatch")
	}
	sourcesJSON, err := json.Marshal(snapshot.Sources)
	if err != nil {
		return err
	}
	itemsJSON, err := json.Marshal(snapshot.Items)
	if err != nil {
		return err
	}
	provJSON, err := json.Marshal(snapshot.Provenance)
	if err != nil {
		return err
	}
	extJSON, err := json.Marshal(snapshot.SnapshotExtensions)
	if err != nil {
		return err
	}
	createdAt := snapshot.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	binding := snapshot.TenantID + ":" + snapshot.SnapshotID
	a, err := s.seal(string(sourcesJSON), binding+":sources")
	if err != nil {
		return err
	}
	b, err := s.seal(string(itemsJSON), binding+":items")
	if err != nil {
		return err
	}
	c, err := s.seal(string(provJSON), binding+":provenance")
	if err != nil {
		return err
	}
	x, err := s.seal(string(extJSON), binding+":extensions")
	if err != nil {
		return err
	}
	legacyInt := 0
	if snapshot.LegacyUnverified {
		legacyInt = 1
	}
	q := s.rebind(fmt.Sprintf(`INSERT INTO %s (
		snapshot_id, evaluation_id, tenant_id, hash,
		sources_json, items_json, provenance_json, created_at, extensions_json, legacy_unverified
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, s.tbl("evidence_snapshots")))
	_, err = exec.ExecContext(ctx, q,
		snapshot.SnapshotID, snapshot.EvaluationID, snapshot.TenantID, snapshot.Hash,
		a, b, c, createdAt.Format(time.RFC3339Nano), x, legacyInt,
	)
	return err
}

func (s *SQLStore) SaveSnapshot(ctx context.Context, snapshot evidence.EvidenceSnapshot) error {
	return s.saveSnapshotExec(ctx, s.db, snapshot)
}

func (s *SQLStore) GetSnapshot(ctx context.Context, tenantID, evaluationID string) (*evidence.EvidenceSnapshot, error) {
	return s.getSnapshotByID(ctx, tenantID, evaluationID, "")
}

func (s *SQLStore) getSnapshotByID(ctx context.Context, tenantID, evaluationID, snapshotID string) (*evidence.EvidenceSnapshot, error) {
	q := s.rebind(fmt.Sprintf(`SELECT legacy_unverified, snapshot_id, evaluation_id, tenant_id, hash,
		sources_json, items_json, provenance_json, created_at, COALESCE(extensions_json, '')
		FROM %s WHERE tenant_id = ? AND evaluation_id = ? AND (? = '' OR snapshot_id = ?)
		ORDER BY created_at DESC LIMIT 1`, s.tbl("evidence_snapshots")))
	var snp evidence.EvidenceSnapshot
	var legacyInt int
	var sourcesStr, itemsStr, provStr, createdStr, extStr string
	err := s.db.QueryRowContext(ctx, q, tenantID, evaluationID, snapshotID, snapshotID).Scan(
		&legacyInt, &snp.SnapshotID, &snp.EvaluationID, &snp.TenantID, &snp.Hash,
		&sourcesStr, &itemsStr, &provStr, &createdStr, &extStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, evidence.ErrSnapshotNotFound
	}
	if err != nil {
		return nil, err
	}
	snp.LegacyUnverified = legacyInt == 1
	binding := tenantID + ":" + snp.SnapshotID
	if extStr != "" {
		if extStr, err = s.open(extStr, binding+":extensions"); err != nil {
			return nil, err
		}
	}
	if sourcesStr, err = s.open(sourcesStr, binding+":sources"); err != nil {
		return nil, err
	}
	if itemsStr, err = s.open(itemsStr, binding+":items"); err != nil {
		return nil, err
	}
	if provStr, err = s.open(provStr, binding+":provenance"); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(sourcesStr), &snp.Sources); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(itemsStr), &snp.Items); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(provStr), &snp.Provenance); err != nil {
		return nil, err
	}
	if extStr != "" {
		if err := json.Unmarshal([]byte(extStr), &snp.SnapshotExtensions); err != nil {
			return nil, err
		}
	}
	snp.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	if snp.LegacyUnverified {
		for i := range snp.Sources {
			snp.Sources[i].ValidationStatus = evidence.ValidationUnverified
			snp.Sources[i].IdentifierValid = false
			snp.Sources[i].RecordExists = false
			snp.Sources[i].ObjectMatched = false
			snp.Sources[i].MaterialVerified = false
		}
		for i := range snp.Items {
			snp.Items[i].Status = evidence.StatusPendingReview
			snp.Items[i].SourceValidation = "unverified"
			snp.Items[i].ScoreApplied = nil
			snp.Items[i].ReviewRequired = true
		}
		return &snp, nil
	}
	h, err := evidence.SnapshotHash(snp)
	if err != nil || h != snp.Hash {
		return nil, errors.New("evidence snapshot integrity failed")
	}
	return &snp, nil
}

func (s *SQLStore) SnapshotHistory(ctx context.Context, tenantID, evaluationID string) ([]evidence.EvidenceSnapshot, error) {
	q := s.rebind(fmt.Sprintf(`SELECT snapshot_id FROM %s WHERE tenant_id = ? AND evaluation_id = ? ORDER BY created_at ASC, snapshot_id ASC`, s.tbl("evidence_snapshots")))
	rows, err := s.db.QueryContext(ctx, q, tenantID, evaluationID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]evidence.EvidenceSnapshot, 0, len(ids))
	for _, id := range ids {
		snp, err := s.getSnapshotByID(ctx, tenantID, evaluationID, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *snp)
	}
	return out, nil
}

func (s *SQLStore) SaveProfile(ctx context.Context, tenantID, profileID string, cfg llm.ProviderConfig, allowPrivate bool) (Profile, error) {
	if strings.TrimSpace(profileID) == "" || cfg.APIKey == "" || cfg.Model == "" {
		return Profile{}, errors.New("profile requires id, model and API key")
	}
	cfg.AllowPrivate = allowPrivate
	if _, err := ssrf.ValidateEndpoint(cfg.BaseURL, allowPrivate); err != nil {
		return Profile{}, err
	}
	if _, err := llm.NewProviderClient(cfg); err != nil {
		return Profile{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Profile{}, err
	}
	defer tx.Rollback()
	var deleted int
	if err := tx.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE tenant_id = ? AND profile_id = ?`, s.tbl("profile_deleted"))), tenantID, profileID).Scan(&deleted); err != nil {
		return Profile{}, err
	}
	if deleted != 0 {
		return Profile{}, ErrProfileDeleted
	}
	var nextVer int
	if err := tx.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT COALESCE(MAX(version), 0) + 1 FROM %s WHERE tenant_id = ? AND profile_id = ?`, s.tbl("provider_profiles"))), tenantID, profileID).Scan(&nextVer); err != nil {
		return Profile{}, err
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return Profile{}, err
	}
	enc, err := s.seal(string(b), tenantID+":"+profileID+":profile")
	if err != nil {
		return Profile{}, err
	}
	q := s.rebind(fmt.Sprintf(`INSERT INTO %s (tenant_id, profile_id, version, config, created_at) VALUES (?, ?, ?, ?, ?)`, s.tbl("provider_profiles")))
	if _, err := tx.ExecContext(ctx, q, tenantID, profileID, nextVer, enc, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return Profile{}, err
	}
	return Profile{ID: profileID, Version: nextVer, Config: cfg}, tx.Commit()
}

func (s *SQLStore) GetProfile(ctx context.Context, tenantID, profileID string, version int, allowPrivate bool) (Profile, error) {
	var p Profile
	var enc string
	q := fmt.Sprintf(`SELECT profile_id, version, config FROM %s WHERE tenant_id = ? AND profile_id = ? AND NOT EXISTS (SELECT 1 FROM %s WHERE tenant_id = ? AND profile_id = ?)`,
		s.tbl("provider_profiles"), s.tbl("profile_deleted"))
	args := []any{tenantID, profileID, tenantID, profileID}
	if version > 0 {
		q += " AND version = ?"
		args = append(args, version)
	}
	q += " ORDER BY version DESC LIMIT 1"
	if err := s.db.QueryRowContext(ctx, s.rebind(q), args...).Scan(&p.ID, &p.Version, &enc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Profile{}, ErrProfileNotFound
		}
		return Profile{}, err
	}
	plain, err := s.open(enc, tenantID+":"+profileID+":profile")
	if err != nil {
		return Profile{}, err
	}
	// SepiLens stored untagged Go fields. Migration re-encrypts the original
	// JSON verbatim, so accept those names only at the storage boundary.
	var stored struct {
		llm.ProviderConfig
		LegacyURL     string `json:"BaseURL"`
		LegacyKey     string `json:"APIKey"`
		LegacyVersion string `json:"AnthropicVersion"`
	}
	if err := json.Unmarshal([]byte(plain), &stored); err != nil {
		return Profile{}, err
	}
	p.Config = stored.ProviderConfig
	if p.Config.BaseURL == "" && p.Config.APIKey == "" {
		p.Config.BaseURL = stored.LegacyURL
		p.Config.APIKey = stored.LegacyKey
		p.Config.AnthropicVersion = stored.LegacyVersion
	}
	if p.Config.BaseURL == "" || p.Config.APIKey == "" {
		return Profile{}, errors.New("incomplete stored provider profile")
	}
	p.Config.AllowPrivate = allowPrivate
	return p, nil
}

func (s *SQLStore) DeleteProfile(ctx context.Context, tenantID, profileID string) error {
	if _, err := s.GetProfile(ctx, tenantID, profileID, 0, true); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.dialect == DialectPostgres {
		q := s.rebind(fmt.Sprintf(`INSERT INTO %s (tenant_id, profile_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, s.tbl("profile_deleted")))
		if _, err := tx.ExecContext(ctx, q, tenantID, profileID); err != nil {
			return err
		}
	} else {
		q := fmt.Sprintf(`INSERT OR IGNORE INTO %s (tenant_id, profile_id) VALUES (?, ?)`, s.tbl("profile_deleted"))
		if _, err := tx.ExecContext(ctx, q, tenantID, profileID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ? AND profile_id = ?`, s.tbl("provider_profiles"))), tenantID, profileID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLStore) SubmitWork(ctx context.Context, tenantID, engineID, resultKind, idempotencyKey, requestHash string, payload []byte, inlineOwner string, lease time.Duration) (Job, bool, error) {
	if len(idempotencyKey) > 256 {
		return Job{}, false, errors.New("idempotency key too long")
	}
	hashedKey := ""
	if idempotencyKey != "" {
		hashedKey = hashIdempotencyKey(idempotencyKey)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, false, err
	}
	defer tx.Rollback()
	if hashedKey != "" {
		var existing Job
		var statusStr string
		q := s.rebind(fmt.Sprintf(`SELECT job_id, request_hash, status, result_kind FROM %s WHERE tenant_id = ? AND idempotency_key = ?`, s.tbl("jobs")))
		err := tx.QueryRowContext(ctx, q, tenantID, hashedKey).Scan(&existing.JobID, &existing.RequestHash, &statusStr, &existing.ResultKind)
		if err == nil {
			existing.TenantID = tenantID
			existing.EngineID = engineID
			existing.Status = JobStatus(statusStr)
			if existing.RequestHash != requestHash {
				return existing, true, ErrConflict
			}
			return existing, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Job{}, false, err
		}
	}
	now := time.Now().UTC()
	j := Job{
		JobID:          RandomID("job-"),
		TenantID:       tenantID,
		EngineID:       engineID,
		ResultKind:     resultKind,
		Status:         StatusQueued,
		Stage:          "queued",
		RequestHash:    requestHash,
		IdempotencyKey: hashedKey,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if inlineOwner != "" {
		j.Status = StatusRunning
		j.Stage = "running"
	}
	encInput, err := s.seal(string(payload), tenantID+":"+j.JobID+":input")
	if err != nil {
		return Job{}, false, err
	}
	qJob := s.rebind(fmt.Sprintf(`INSERT INTO %s (job_id, tenant_id, engine_id, status, result_kind, request_hash, idempotency_key, stage, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, s.tbl("jobs")))
	if _, err := tx.ExecContext(ctx, qJob, j.JobID, tenantID, engineID, string(j.Status), resultKind, requestHash, nullStr(hashedKey), j.Stage, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		return Job{}, false, err
	}
	qInput := s.rebind(fmt.Sprintf(`INSERT INTO %s (job_id, tenant_id, payload) VALUES (?, ?, ?)`, s.tbl("work_inputs")))
	if _, err := tx.ExecContext(ctx, qInput, j.JobID, tenantID, encInput); err != nil {
		return Job{}, false, err
	}
	if inlineOwner != "" {
		if lease <= 0 {
			lease = 30 * time.Second
		}
		qLease := s.rebind(fmt.Sprintf(`UPDATE %s SET owner = ?, lease_until = ?, external_started = 1 WHERE job_id = ?`, s.tbl("work_inputs")))
		if _, err := tx.ExecContext(ctx, qLease, inlineOwner, now.Add(lease).Format(time.RFC3339Nano), j.JobID); err != nil {
			return Job{}, false, err
		}
	}
	if err := s.appendEventTx(ctx, tx, j.JobID, j.Stage); err != nil {
		return Job{}, false, err
	}
	return j, false, tx.Commit()
}

func (s *SQLStore) ReadWorkInput(ctx context.Context, tenantID, jobID string) ([]byte, error) {
	var enc string
	q := s.rebind(fmt.Sprintf(`SELECT payload FROM %s WHERE tenant_id = ? AND job_id = ?`, s.tbl("work_inputs")))
	if err := s.db.QueryRowContext(ctx, q, tenantID, jobID).Scan(&enc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrJobNotFound
		}
		return nil, err
	}
	plain, err := s.open(enc, tenantID+":"+jobID+":input")
	if err != nil {
		return nil, err
	}
	return []byte(plain), nil
}

func (s *SQLStore) ClaimNextWork(ctx context.Context, lease time.Duration) (WorkTask, bool, error) {
	if lease <= 0 {
		lease = 30 * time.Second
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkTask{}, false, err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	tJobs := s.tbl("jobs")
	tWork := s.tbl("work_inputs")
	tEvents := s.tbl("job_events")

	// Recover durable local baselines after an interrupted external call without retrying the model.
	qInterrupted := s.rebind(fmt.Sprintf(`SELECT j.job_id, j.tenant_id, j.result_json FROM %s j JOIN %s w ON w.job_id = j.job_id WHERE j.status = 'running' AND w.external_started = 1 AND w.lease_until < ? AND j.result_json IS NOT NULL`, tJobs, tWork))
	rows, err := tx.QueryContext(ctx, qInterrupted, now)
	if err != nil {
		return WorkTask{}, false, err
	}
	var interrupted [][3]string
	for rows.Next() {
		var row [3]string
		if err := rows.Scan(&row[0], &row[1], &row[2]); err != nil {
			rows.Close()
			return WorkTask{}, false, err
		}
		interrupted = append(interrupted, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return WorkTask{}, false, err
	}
	rows.Close()

	for _, row := range interrupted {
		plain, decErr := s.open(row[2], row[1]+":"+row[0]+":result")
		var result map[string]any
		if decErr != nil || json.Unmarshal([]byte(plain), &result) != nil || result == nil {
			if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`UPDATE %s SET result_json = NULL, status = 'failed', stage = 'baseline_integrity_failed', updated_at = ? WHERE job_id = ? AND tenant_id = ?`, tJobs)), now, row[0], row[1]); err != nil {
				return WorkTask{}, false, err
			}
			if err := s.appendEventTx(ctx, tx, row[0], "baseline_integrity_failed"); err != nil {
				return WorkTask{}, false, err
			}
			continue
		}
		result["delivery_status"] = "failed"
		result["failure_code"] = "AI_EXECUTION_INTERRUPTED"
		result["settlement_eligible"] = false
		b, _ := json.Marshal(result)
		enc, err := s.seal(string(b), row[1]+":"+row[0]+":result")
		if err != nil {
			return WorkTask{}, false, err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`UPDATE %s SET result_json = ? WHERE job_id = ? AND tenant_id = ?`, tJobs)), enc, row[0], row[1]); err != nil {
			return WorkTask{}, false, err
		}
	}

	// Mark expired external-started jobs as interrupted (never silently re-run LLM calls).
	qEvInterrupted := s.rebind(fmt.Sprintf(`INSERT INTO %s (job_id, seq, stage, payload_json, created_at)
		SELECT j.job_id, COALESCE((SELECT MAX(seq) FROM %s WHERE job_id = j.job_id), 0) + 1, 'interrupted', '{"stage":"interrupted","regeneration_required":true}', ?
		FROM %s j JOIN %s w ON w.job_id = j.job_id
		WHERE j.status = 'running' AND w.external_started = 1 AND w.lease_until < ?`, tEvents, tEvents, tJobs, tWork))
	if _, err := tx.ExecContext(ctx, qEvInterrupted, now, now); err != nil {
		return WorkTask{}, false, err
	}
	qFailInterrupted := s.rebind(fmt.Sprintf(`UPDATE %s SET status = 'failed', stage = 'interrupted', updated_at = ?
		WHERE status = 'running' AND job_id IN (SELECT job_id FROM %s WHERE external_started = 1 AND lease_until < ?)`, tJobs, tWork))
	if _, err := tx.ExecContext(ctx, qFailInterrupted, now, now); err != nil {
		return WorkTask{}, false, err
	}

	qClaim := fmt.Sprintf(`SELECT j.job_id, j.tenant_id, j.engine_id, j.result_kind, w.payload
		FROM %s j JOIN %s w ON w.job_id = j.job_id
		WHERE j.status = 'queued' OR (j.status = 'running' AND w.external_started = 0 AND w.lease_until < ?)
		ORDER BY j.created_at ASC LIMIT 1`, tJobs, tWork)
	if s.dialect == DialectPostgres {
		qClaim += " FOR UPDATE OF j SKIP LOCKED"
	}

	var task WorkTask
	var enc string
	err = tx.QueryRowContext(ctx, s.rebind(qClaim), now).Scan(&task.JobID, &task.TenantID, &task.EngineID, &task.ResultKind, &enc)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return WorkTask{}, false, err
		}
		return WorkTask{}, false, nil
	}
	if err != nil {
		return WorkTask{}, false, err
	}
	plain, decErr := s.open(enc, task.TenantID+":"+task.JobID+":input")
	if decErr != nil {
		if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`UPDATE %s SET status = 'failed', stage = 'input_integrity_failed', updated_at = ? WHERE job_id = ?`, tJobs)), now, task.JobID); err != nil {
			return WorkTask{}, false, err
		}
		if err := s.appendEventTx(ctx, tx, task.JobID, "input_integrity_failed"); err != nil {
			return WorkTask{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return WorkTask{}, false, err
		}
		return WorkTask{}, false, decErr
	}
	task.Payload = []byte(plain)
	task.Owner = RandomID("lease-")
	if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`UPDATE %s SET owner = ?, lease_until = ? WHERE job_id = ?`, tWork)), task.Owner, time.Now().UTC().Add(lease).Format(time.RFC3339Nano), task.JobID); err != nil {
		return WorkTask{}, false, err
	}
	if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`UPDATE %s SET status = 'running', stage = 'running', updated_at = ? WHERE job_id = ?`, tJobs)), now, task.JobID); err != nil {
		return WorkTask{}, false, err
	}
	if err := s.appendEventTx(ctx, tx, task.JobID, "running"); err != nil {
		return WorkTask{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return WorkTask{}, false, err
	}
	return task, true, nil
}

func (s *SQLStore) RenewLease(ctx context.Context, jobID, owner string, lease time.Duration) (bool, error) {
	if lease <= 0 {
		lease = 30 * time.Second
	}
	var status string
	if err := s.db.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT status FROM %s WHERE job_id = ?`, s.tbl("jobs"))), jobID).Scan(&status); err != nil || status != string(StatusRunning) {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, s.rebind(fmt.Sprintf(`UPDATE %s SET lease_until = ? WHERE job_id = ? AND owner = ?`, s.tbl("work_inputs"))), time.Now().UTC().Add(lease).Format(time.RFC3339Nano), jobID, owner)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *SQLStore) MarkExternalStarted(ctx context.Context, jobID, owner string) error {
	q := s.rebind(fmt.Sprintf(`UPDATE %s SET external_started = 1 WHERE job_id = ? AND owner = ? AND EXISTS (SELECT 1 FROM %s WHERE job_id = ? AND status = 'running')`, s.tbl("work_inputs"), s.tbl("jobs")))
	res, err := s.db.ExecContext(ctx, q, jobID, owner, jobID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrLeaseLost
	}
	return nil
}

func (s *SQLStore) CheckpointBaseline(ctx context.Context, tenantID, jobID, resultJSON string, snapshot evidence.EvidenceSnapshot) error {
	enc, err := s.seal(resultJSON, tenantID+":"+jobID+":result")
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.rebind(fmt.Sprintf(`UPDATE %s SET result_json = ? WHERE job_id = ? AND tenant_id = ? AND status = 'running' AND EXISTS (SELECT 1 FROM %s WHERE job_id = ? AND external_started = 0)`, s.tbl("jobs"), s.tbl("work_inputs")))
	res, err := tx.ExecContext(ctx, q, enc, jobID, tenantID, jobID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("baseline checkpoint lease unavailable")
	}
	if err := s.saveSnapshotExec(ctx, tx, snapshot); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLStore) CompleteWork(ctx context.Context, tenantID, jobID, owner string, status JobStatus, stage, resultJSON string, errorJSON *string, snapshot *evidence.EvidenceSnapshot) error {
	encRes, err := s.seal(resultJSON, tenantID+":"+jobID+":result")
	if err != nil {
		return err
	}
	var encErr any
	if errorJSON != nil {
		v, err := s.seal(*errorJSON, tenantID+":"+jobID+":error")
		if err != nil {
			return err
		}
		encErr = v
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.rebind(fmt.Sprintf(`UPDATE %s SET status = ?, stage = ?, progress = 100, result_json = ?, error_json = ?, updated_at = ?
		WHERE job_id = ? AND tenant_id = ? AND status = 'running' AND EXISTS (SELECT 1 FROM %s WHERE job_id = ? AND owner = ?)`, s.tbl("jobs"), s.tbl("work_inputs")))
	res, err := tx.ExecContext(ctx, q, string(status), stage, encRes, encErr, time.Now().UTC().Format(time.RFC3339Nano), jobID, tenantID, jobID, owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("task cancelled or lease lost")
	}
	if snapshot != nil {
		if err := s.saveSnapshotExec(ctx, tx, *snapshot); err != nil {
			return err
		}
	}
	if err := s.appendEventTx(ctx, tx, jobID, stage); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLStore) FailWork(ctx context.Context, tenantID, jobID, owner, errorJSON string) error {
	encErr, err := s.seal(errorJSON, tenantID+":"+jobID+":error")
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.rebind(fmt.Sprintf(`UPDATE %s SET status = 'failed', stage = 'failed', error_json = ?, updated_at = ?
		WHERE job_id = ? AND status = 'running' AND EXISTS (SELECT 1 FROM %s WHERE job_id = ? AND owner = ?)`, s.tbl("jobs"), s.tbl("work_inputs")))
	res, err := tx.ExecContext(ctx, q, encErr, time.Now().UTC().Format(time.RFC3339Nano), jobID, jobID, owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil
	}
	if err := s.appendEventTx(ctx, tx, jobID, "failed"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLStore) PurgeJob(ctx context.Context, tenantID, jobID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var status string
	if err := tx.QueryRowContext(ctx, s.rebind(fmt.Sprintf(`SELECT status FROM %s WHERE tenant_id = ? AND job_id = ?`, s.tbl("jobs"))), tenantID, jobID).Scan(&status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrJobNotFound
		}
		return err
	}
	if status == string(StatusRunning) || status == string(StatusQueued) {
		return errors.New("cancel active job before deletion")
	}
	for _, table := range []string{"job_events", "work_inputs"} {
		if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`DELETE FROM %s WHERE job_id = ?`, s.tbl(table))), jobID); err != nil {
			return err
		}
	}
	for _, table := range []string{"reviews", "evidence_snapshots", "audit_versions"} {
		if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ? AND evaluation_id = ?`, s.tbl(table))), tenantID, jobID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, s.rebind(fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ? AND job_id = ?`, s.tbl("jobs"))), tenantID, jobID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLStore) PurgeTenant(ctx context.Context, tenantID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	tombstone := fmt.Sprintf(`INSERT OR IGNORE INTO %s (tenant_id, profile_id) SELECT DISTINCT tenant_id, profile_id FROM %s WHERE tenant_id = ?`, s.tbl("profile_deleted"), s.tbl("provider_profiles"))
	if s.dialect == DialectPostgres {
		tombstone = fmt.Sprintf(`INSERT INTO %s (tenant_id, profile_id) SELECT DISTINCT tenant_id, profile_id FROM %s WHERE tenant_id = ? ON CONFLICT DO NOTHING`, s.tbl("profile_deleted"), s.tbl("provider_profiles"))
	}

	stmts := []string{
		fmt.Sprintf(`DELETE FROM %s WHERE job_id IN (SELECT job_id FROM %s WHERE tenant_id = ?)`, s.tbl("job_events"), s.tbl("jobs")),
		fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ?`, s.tbl("work_inputs")),
		fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ?`, s.tbl("reviews")),
		fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ?`, s.tbl("evidence_snapshots")),
		fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ?`, s.tbl("audit_versions")),
		fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ?`, s.tbl("jobs")),
		tombstone,
		fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = ?`, s.tbl("provider_profiles")),
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, s.rebind(stmt), tenantID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *SQLStore) ListExpiredJobs(ctx context.Context, before time.Time) ([][2]string, error) {
	q := s.rebind(fmt.Sprintf(`SELECT tenant_id, job_id FROM %s WHERE status NOT IN ('queued','running') AND created_at < ?`, s.tbl("jobs")))
	rows, err := s.db.QueryContext(ctx, q, before.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var pair [2]string
		if err := rows.Scan(&pair[0], &pair[1]); err != nil {
			return nil, err
		}
		out = append(out, pair)
	}
	return out, rows.Err()
}

func (s *SQLStore) appendEventTx(ctx context.Context, tx *sql.Tx, jobID, stage string) error {
	q := s.rebind(fmt.Sprintf(`INSERT INTO %s (job_id, seq, stage, payload_json, created_at)
		SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, ?, ? FROM %s WHERE job_id = ?`, s.tbl("job_events"), s.tbl("job_events")))
	_, err := tx.ExecContext(ctx, q, jobID, stage, `{"stage":"`+stage+`"}`, time.Now().UTC().Format(time.RFC3339Nano), jobID)
	return err
}

// RandomID generates a cryptographically random hex identifier prefixed with prefix.
func RandomID(prefix string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("random source unavailable")
	}
	return prefix + hex.EncodeToString(b)
}

func hashIdempotencyKey(key string) string {
	d := sha256.Sum256([]byte(key))
	return hex.EncodeToString(d[:])
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
