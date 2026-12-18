package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
)

// SaveReport stores r under r.JobID, replacing the previous one. A report
// saved after the job was deleted gets the same expiry as one saved before.
func (s *Store) SaveReport(ctx context.Context, r job.Report) error {
	body, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("store: report %s: %w", r.JobID, err)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var (
			state            string
			deleted, expires sql.NullInt64
		)
		err := tx.QueryRowContext(ctx, `SELECT state, deleted_at FROM jobs WHERE id = ?`, r.JobID).Scan(&state, &deleted)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: job %s", ErrNotFound, r.JobID)
		}
		if err != nil {
			return fmt.Errorf("store: report %s: %w", r.JobID, err)
		}
		if state == string(job.Deleted) {
			expires = toNull(fromNull(deleted).Add(reportRetention))
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO reports (job_id, body, expires_at) VALUES (?, ?, ?)
			ON CONFLICT (job_id) DO UPDATE SET body = excluded.body, expires_at = excluded.expires_at`,
			r.JobID, string(body), expires)
		if err != nil {
			return fmt.Errorf("store: report %s: %w", r.JobID, err)
		}
		return nil
	})
}

func (s *Store) Report(ctx context.Context, id job.ID) (job.Report, error) {
	var body string
	err := s.db.QueryRowContext(ctx, `SELECT body FROM reports WHERE job_id = ?`, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return job.Report{}, fmt.Errorf("%w: report of job %s", ErrNotFound, id)
	}
	if err != nil {
		return job.Report{}, fmt.Errorf("store: report %s: %w", id, err)
	}
	var r job.Report
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		return job.Report{}, fmt.Errorf("store: report %s: %w", id, err)
	}
	return r, nil
}

// ReportExpiries returns when each expiring report expires: the reports of
// deleted jobs.
func (s *Store) ReportExpiries(ctx context.Context) (map[job.ID]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT job_id, expires_at FROM reports WHERE expires_at IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("store: report expiries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[job.ID]time.Time{}
	for rows.Next() {
		var (
			id job.ID
			at int64
		)
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("store: report expiries: %w", err)
		}
		out[id] = time.Unix(0, at)
	}
	return out, rows.Err()
}

func (s *Store) DeleteReport(ctx context.Context, id job.ID) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM reports WHERE job_id = ?`, id); err != nil {
		return fmt.Errorf("store: delete report %s: %w", id, err)
	}
	return nil
}
