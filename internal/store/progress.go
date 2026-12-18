package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/srliao/snzbd/internal/core/job"
)

// Progress is one job's durable download state: a done bitmap per file
// index, and whether any article so far was damaged.
type Progress struct {
	JobID   job.ID
	Damaged bool
	Done    map[int][]byte
}

// SaveProgress saves many jobs' progress in one transaction. A job not in
// downloading is skipped and returned in rejected; the others still save.
func (s *Store) SaveProgress(ctx context.Context, ps []Progress) (rejected []job.ID, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		rejected = nil
		mark, err := tx.PrepareContext(ctx, `UPDATE jobs SET damaged = ? WHERE id = ? AND state = 'downloading'`)
		if err != nil {
			return fmt.Errorf("store: save progress: %w", err)
		}
		defer func() { _ = mark.Close() }()
		put, err := tx.PrepareContext(ctx, `INSERT INTO progress (job_id, file_index, done) VALUES (?, ?, ?)
			ON CONFLICT (job_id, file_index) DO UPDATE SET done = excluded.done`)
		if err != nil {
			return fmt.Errorf("store: save progress: %w", err)
		}
		defer func() { _ = put.Close() }()
		for _, p := range ps {
			res, err := mark.ExecContext(ctx, p.Damaged, p.JobID)
			if err != nil {
				return fmt.Errorf("store: save progress %s: %w", p.JobID, err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return fmt.Errorf("store: save progress %s: %w", p.JobID, err)
			} else if n == 0 {
				rejected = append(rejected, p.JobID)
				continue
			}
			for i, done := range p.Done {
				if _, err := put.ExecContext(ctx, p.JobID, i, done); err != nil {
					return fmt.Errorf("store: save progress %s file %d: %w", p.JobID, i, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rejected, nil
}

// Progress returns the job's saved progress. Done is empty when nothing was
// saved.
func (s *Store) Progress(ctx context.Context, id job.ID) (Progress, error) {
	p := Progress{JobID: id, Done: map[int][]byte{}}
	err := s.db.QueryRowContext(ctx, `SELECT damaged FROM jobs WHERE id = ?`, id).Scan(&p.Damaged)
	if errors.Is(err, sql.ErrNoRows) {
		return Progress{}, fmt.Errorf("%w: job %s", ErrNotFound, id)
	}
	if err != nil {
		return Progress{}, fmt.Errorf("store: progress %s: %w", id, err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT file_index, done FROM progress WHERE job_id = ?`, id)
	if err != nil {
		return Progress{}, fmt.Errorf("store: progress %s: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			i    int
			done []byte
		)
		if err := rows.Scan(&i, &done); err != nil {
			return Progress{}, fmt.Errorf("store: progress %s: %w", id, err)
		}
		p.Done[i] = done
	}
	return p, rows.Err()
}
