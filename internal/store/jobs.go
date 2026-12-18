package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
)

// reportRetention is how long a deleted job's report stays readable.
const reportRetention = 14 * 24 * time.Hour

const jobColumns = `id, key, name, folder, category, source, priority, position, state, reason,
	output_name, output_path, damaged, purge_pending, added_at, finished_at, deleted_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanJob(r rowScanner) (job.Job, error) {
	var (
		j                 job.Job
		state, reason     string
		added             int64
		finished, deleted sql.NullInt64
	)
	err := r.Scan(&j.ID, &j.Key, &j.Name, &j.Folder, &j.Category, &j.Source, &j.Priority, &j.Position,
		&state, &reason, &j.OutputName, &j.OutputPath, &j.Damaged, &j.PurgePending, &added, &finished, &deleted)
	if err != nil {
		return job.Job{}, err
	}
	if j.State, err = job.ParseState(state); err != nil {
		return job.Job{}, fmt.Errorf("store: job %s: %w", j.ID, err)
	}
	if reason != "" {
		if j.Reason, err = job.ParseReason(reason); err != nil {
			return job.Job{}, fmt.Errorf("store: job %s: %w", j.ID, err)
		}
	}
	j.Added = time.Unix(0, added)
	j.Finished = fromNull(finished)
	j.Deleted = fromNull(deleted)
	return j, nil
}

func toNull(t time.Time) sql.NullInt64 {
	if t.IsZero() {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.UnixNano(), Valid: true}
}

func fromNull(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return time.Unix(0, n.Int64)
}

// InsertJobIfNew stores j and its NZB unless a job with the same key exists
// in a state other than failed or deleted. In that case it returns the
// existing job and existed = true. The store assigns Position in arrival
// order.
func (s *Store) InsertJobIfNew(ctx context.Context, j job.Job, nzb []byte) (stored job.Job, existed bool, err error) {
	gz, err := compress(nzb)
	if err != nil {
		return job.Job{}, false, err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		old, err := scanJob(tx.QueryRowContext(ctx,
			`SELECT `+jobColumns+` FROM jobs WHERE key = ? AND state NOT IN ('failed', 'deleted')`, j.Key))
		switch {
		case err == nil:
			stored, existed = old, true
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("store: find key: %w", err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) + 1 FROM jobs`).Scan(&j.Position); err != nil {
			return fmt.Errorf("store: position: %w", err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO jobs (`+jobColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			j.ID, j.Key, j.Name, j.Folder, j.Category, j.Source, j.Priority, j.Position, j.State, j.Reason,
			j.OutputName, j.OutputPath, j.Damaged, j.PurgePending, j.Added.UnixNano(), toNull(j.Finished), toNull(j.Deleted))
		if err != nil {
			return fmt.Errorf("store: insert job %s: %w", j.ID, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO nzbs (job_id, gz) VALUES (?, ?)`, j.ID, gz); err != nil {
			return fmt.Errorf("store: insert nzb %s: %w", j.ID, err)
		}
		stored = j
		return nil
	})
	return stored, existed, err
}

// UpdateState writes j over the stored row only while the stored state is
// from. A lost compare-and-set returns ErrStateChanged. A move to completed,
// failed or deleted drops the job's progress rows, and a move to deleted
// starts the report's retention clock at j.Deleted. ID, Key, Source and
// Added never change.
func (s *Store) UpdateState(ctx context.Context, from job.State, j job.Job) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE jobs SET name = ?, folder = ?, category = ?, priority = ?, position = ?,
			state = ?, reason = ?, output_name = ?, output_path = ?, damaged = ?, purge_pending = ?,
			finished_at = ?, deleted_at = ? WHERE id = ? AND state = ?`,
			j.Name, j.Folder, j.Category, j.Priority, j.Position, j.State, j.Reason, j.OutputName, j.OutputPath,
			j.Damaged, j.PurgePending, toNull(j.Finished), toNull(j.Deleted), j.ID, from)
		if err := casResult(ctx, tx, j.ID, from, res, err); err != nil {
			return err
		}
		switch j.State {
		case job.Completed, job.Failed, job.Deleted:
			if _, err := tx.ExecContext(ctx, `DELETE FROM progress WHERE job_id = ?`, j.ID); err != nil {
				return fmt.Errorf("store: drop progress %s: %w", j.ID, err)
			}
		}
		if j.State == job.Deleted && from != job.Deleted {
			if _, err := tx.ExecContext(ctx, `UPDATE reports SET expires_at = ? WHERE job_id = ?`,
				j.Deleted.Add(reportRetention).UnixNano(), j.ID); err != nil {
				return fmt.Errorf("store: expire report %s: %w", j.ID, err)
			}
		}
		return nil
	})
}

// RemoveJob deletes the job row, its NZB, progress and report, only while
// the job is still in state expected.
func (s *Store) RemoveJob(ctx context.Context, id job.ID, expected job.State) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE id = ? AND state = ?`, id, expected)
		return casResult(ctx, tx, id, expected, res, err)
	})
}

func casResult(ctx context.Context, tx *sql.Tx, id job.ID, from job.State, res sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("store: job %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: job %s: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	var now string
	switch err := tx.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?`, id).Scan(&now); {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: job %s", ErrNotFound, id)
	case err != nil:
		return fmt.Errorf("store: job %s: %w", id, err)
	}
	return fmt.Errorf("%w: job %s is %s, not %s", ErrStateChanged, id, now, from)
}

// Jobs returns every job row, in arrival order.
func (s *Store) Jobs(ctx context.Context) ([]job.Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs ORDER BY position`)
	if err != nil {
		return nil, fmt.Errorf("store: jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []job.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: jobs: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// NZB returns the job's NZB bytes as they were added.
func (s *Store) NZB(ctx context.Context, id job.ID) ([]byte, error) {
	var gz []byte
	err := s.db.QueryRowContext(ctx, `SELECT gz FROM nzbs WHERE job_id = ?`, id).Scan(&gz)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: nzb of job %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("store: nzb %s: %w", id, err)
	}
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("store: nzb %s: %w", id, err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("store: nzb %s: %w", id, err)
	}
	return b, nil
}

func compress(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		return nil, fmt.Errorf("store: gzip nzb: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("store: gzip nzb: %w", err)
	}
	return buf.Bytes(), nil
}
