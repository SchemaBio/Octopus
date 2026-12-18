package store

import (
	"context"
	"fmt"
	"time"
)

// MigrationSummary reports record counts copied from a legacy SepiLens v2 SQLite
// database into a target SQLStore (typically PostgreSQL ai_* tables).
type MigrationSummary struct {
	Jobs             int
	JobEvents        int
	WorkInputs       int
	Reviews          int
	Snapshots        int
	AuditVersions    int
	Profiles         int
	ProfileTombstone int
}

// MigrateSQLiteToStore idempotently copies non-expired encrypted records from a
// legacy SepiLens v2 SQLite SQLStore into dst (re-authenticating every ciphertext
// with src's cipher and re-sealing with dst's cipher). Existing primary keys in
// dst are skipped so reruns remain safe.
func MigrateSQLiteToStore(ctx context.Context, src, dst *SQLStore, cutoff time.Time) (MigrationSummary, error) {
	var summary MigrationSummary
	if src == nil || dst == nil {
		return summary, fmt.Errorf("source and destination stores are required")
	}
	if err := src.InitializeEncryption(ctx); err != nil {
		return summary, fmt.Errorf("verify source encryption: %w", err)
	}
	if err := dst.Migrate(ctx); err != nil {
		return summary, fmt.Errorf("migrate destination schema: %w", err)
	}
	if err := dst.InitializeEncryption(ctx); err != nil {
		return summary, fmt.Errorf("verify destination encryption: %w", err)
	}

	cutoffStr := ""
	if !cutoff.IsZero() {
		cutoffStr = cutoff.UTC().Format(time.RFC3339Nano)
	}

	// 1. Jobs
	jobQuery := fmt.Sprintf(`SELECT job_id, tenant_id, engine_id, status, result_kind, request_hash,
		COALESCE(idempotency_key, ''), stage, progress, COALESCE(result_json, ''),
		COALESCE(error_json, ''), created_at, updated_at
		FROM %s WHERE ? = '' OR created_at >= ?`, src.tbl("jobs"))
	rows, err := src.db.QueryContext(ctx, src.rebind(jobQuery), cutoffStr, cutoffStr)
	if err != nil {
		return summary, err
	}
	var migratedJobIDs []string
	var jobRows []Job
	for rows.Next() {
		var j Job
		var statusStr, createdStr, updatedStr string
		if err := rows.Scan(&j.JobID, &j.TenantID, &j.EngineID, &statusStr, &j.ResultKind, &j.RequestHash,
			&j.IdempotencyKey, &j.Stage, &j.Progress, &j.ResultJSON, &j.ErrorJSON, &createdStr, &updatedStr); err != nil {
			rows.Close()
			return summary, err
		}
		j.Status = JobStatus(statusStr)
		j.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
		j.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
		j, err = src.decryptJob(j)
		if err != nil {
			rows.Close()
			return summary, fmt.Errorf("decrypt job %s: %w", j.JobID, err)
		}
		jobRows = append(jobRows, j)
		migratedJobIDs = append(migratedJobIDs, j.JobID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return summary, err
	}
	rows.Close()

	for _, j := range jobRows {
		if _, err := dst.GetJob(ctx, j.TenantID, j.JobID); err == nil {
			continue
		}
		if err := dst.CreateJob(ctx, j); err != nil {
			return summary, fmt.Errorf("copy job %s: %w", j.JobID, err)
		}
		summary.Jobs++

		// Work input
		if rawInput, err := src.ReadWorkInput(ctx, j.TenantID, j.JobID); err == nil {
			enc, err := dst.seal(string(rawInput), j.TenantID+":"+j.JobID+":input")
			if err != nil {
				return summary, err
			}
			ins := fmt.Sprintf(`INSERT INTO %s (job_id, tenant_id, payload) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, dst.tbl("work_inputs"))
			if dst.dialect == DialectSQLite {
				ins = fmt.Sprintf(`INSERT OR IGNORE INTO %s (job_id, tenant_id, payload) VALUES (?, ?, ?)`, dst.tbl("work_inputs"))
			}
			if _, err := dst.db.ExecContext(ctx, dst.rebind(ins), j.JobID, j.TenantID, enc); err != nil {
				return summary, err
			}
			summary.WorkInputs++
		}

		// Events
		events, err := src.GetEvents(ctx, j.JobID, 0)
		if err != nil {
			return summary, err
		}
		for _, ev := range events {
			ins := fmt.Sprintf(`INSERT INTO %s (job_id, seq, stage, payload_json, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, dst.tbl("job_events"))
			if dst.dialect == DialectSQLite {
				ins = fmt.Sprintf(`INSERT OR IGNORE INTO %s (job_id, seq, stage, payload_json, created_at) VALUES (?, ?, ?, ?, ?)`, dst.tbl("job_events"))
			}
			if _, err := dst.db.ExecContext(ctx, dst.rebind(ins), ev.JobID, ev.Seq, ev.Stage, ev.PayloadJSON, ev.CreatedAt.Format(time.RFC3339Nano)); err != nil {
				return summary, err
			}
			summary.JobEvents++
		}

		// Evidence snapshots
		snaps, err := src.SnapshotHistory(ctx, j.TenantID, j.JobID)
		if err != nil {
			return summary, err
		}
		for _, snp := range snaps {
			if err := dst.SaveSnapshot(ctx, snp); err == nil {
				summary.Snapshots++
			}
		}

		// Reviews
		reviews, err := src.GetReviews(ctx, j.TenantID, j.JobID)
		if err != nil {
			return summary, err
		}
		for _, r := range reviews {
			r.ExpectedUpdatedAt = time.Time{}
			if err := dst.AddReview(ctx, r); err != nil {
				return summary, err
			}
			summary.Reviews++
		}

		// Audit versions
		versions, err := src.GetAuditVersions(ctx, j.TenantID, j.JobID)
		if err != nil {
			return summary, err
		}
		for _, av := range versions {
			if err := dst.SaveAuditVersion(ctx, av); err == nil {
				summary.AuditVersions++
			}
		}
	}
	_ = migratedJobIDs

	// 2. Provider profile tombstones
	delRows, err := src.db.QueryContext(ctx, fmt.Sprintf(`SELECT tenant_id, profile_id FROM %s`, src.tbl("profile_deleted")))
	if err != nil {
		return summary, err
	}
	var tombstones [][2]string
	for delRows.Next() {
		var p [2]string
		if err := delRows.Scan(&p[0], &p[1]); err != nil {
			delRows.Close()
			return summary, err
		}
		tombstones = append(tombstones, p)
	}
	delRows.Close()
	for _, p := range tombstones {
		ins := fmt.Sprintf(`INSERT INTO %s (tenant_id, profile_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, dst.tbl("profile_deleted"))
		if dst.dialect == DialectSQLite {
			ins = fmt.Sprintf(`INSERT OR IGNORE INTO %s (tenant_id, profile_id) VALUES (?, ?)`, dst.tbl("profile_deleted"))
		}
		res, err := dst.db.ExecContext(ctx, dst.rebind(ins), p[0], p[1])
		if err != nil {
			return summary, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			summary.ProfileTombstone++
		}
	}

	// 3. Provider profiles
	profRows, err := src.db.QueryContext(ctx, fmt.Sprintf(`SELECT tenant_id, profile_id, version, config, created_at FROM %s ORDER BY version ASC`, src.tbl("provider_profiles")))
	if err != nil {
		return summary, err
	}
	type rawProf struct {
		tenant, id, enc, created string
		version                  int
	}
	var profs []rawProf
	for profRows.Next() {
		var rp rawProf
		if err := profRows.Scan(&rp.tenant, &rp.id, &rp.version, &rp.enc, &rp.created); err != nil {
			profRows.Close()
			return summary, err
		}
		profs = append(profs, rp)
	}
	profRows.Close()
	for _, rp := range profs {
		plain, err := src.open(rp.enc, rp.tenant+":"+rp.id+":profile")
		if err != nil {
			return summary, fmt.Errorf("decrypt profile %s/%s: %w", rp.tenant, rp.id, err)
		}
		reEnc, err := dst.seal(plain, rp.tenant+":"+rp.id+":profile")
		if err != nil {
			return summary, err
		}
		ins := fmt.Sprintf(`INSERT INTO %s (tenant_id, profile_id, version, config, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, dst.tbl("provider_profiles"))
		if dst.dialect == DialectSQLite {
			ins = fmt.Sprintf(`INSERT OR IGNORE INTO %s (tenant_id, profile_id, version, config, created_at) VALUES (?, ?, ?, ?, ?)`, dst.tbl("provider_profiles"))
		}
		res, err := dst.db.ExecContext(ctx, dst.rebind(ins), rp.tenant, rp.id, rp.version, reEnc, rp.created)
		if err != nil {
			return summary, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			summary.Profiles++
		}
	}

	return summary, nil
}
