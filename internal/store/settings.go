package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/srliao/snzbd/internal/core/settings"
)

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Settings returns the saved settings, or settings.Default() when none were
// ever saved.
func (s *Store) Settings(ctx context.Context) (settings.Settings, error) {
	return readSettings(ctx, s.db)
}

// SaveSettings replaces every setting, provider and category. The caller
// validates first.
func (s *Store) SaveSettings(ctx context.Context, set settings.Settings) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return writeSettings(ctx, tx, set) })
}

// SeedAPIKey makes sure the settings hold an API key and returns them. A
// stored key always wins; a different non-empty seed only logs a warning.
// With no stored key, the seed is saved, or a random key when seed is empty.
func (s *Store) SeedAPIKey(ctx context.Context, seed string) (settings.Settings, error) {
	var set settings.Settings
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if set, err = readSettings(ctx, tx); err != nil {
			return err
		}
		if set.APIKey != "" {
			if seed != "" && seed != string(set.APIKey) {
				s.log.Warn("SNZBD_SEED_API_KEY differs from the stored API key; the stored key is kept")
			}
			return nil
		}
		key := seed
		if key == "" {
			key = randomKey()
		}
		set.APIKey = settings.Secret(key)
		return writeSettings(ctx, tx, set)
	})
	if err != nil {
		return settings.Settings{}, err
	}
	return set, nil
}

// randomKey returns 32 hex characters, the shape of a SABnzbd API key.
func randomKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func readSettings(ctx context.Context, q querier) (settings.Settings, error) {
	var set settings.Settings
	var key string
	err := q.QueryRowContext(ctx, `SELECT api_key, cleanup_arr_delete, cleanup_days FROM settings WHERE id = 1`).
		Scan(&key, &set.Cleanup.ArrDelete, &set.Cleanup.Days)
	if errors.Is(err, sql.ErrNoRows) {
		return settings.Default(), nil
	}
	if err != nil {
		return settings.Settings{}, fmt.Errorf("store: settings: %w", err)
	}
	set.APIKey = settings.Secret(key)

	rows, err := q.QueryContext(ctx, `SELECT host, port, username, password, connections, grp, pipeline_depth
		FROM providers ORDER BY position`)
	if err != nil {
		return settings.Settings{}, fmt.Errorf("store: providers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var p settings.Provider
		var pw string
		if err := rows.Scan(&p.Host, &p.Port, &p.User, &pw, &p.Connections, &p.Group, &p.PipelineDepth); err != nil {
			return settings.Settings{}, fmt.Errorf("store: providers: %w", err)
		}
		p.Password = settings.Secret(pw)
		set.Providers = append(set.Providers, p)
	}
	if err := rows.Err(); err != nil {
		return settings.Settings{}, fmt.Errorf("store: providers: %w", err)
	}

	crows, err := q.QueryContext(ctx, `SELECT name, folder, is_default FROM categories ORDER BY position`)
	if err != nil {
		return settings.Settings{}, fmt.Errorf("store: categories: %w", err)
	}
	defer func() { _ = crows.Close() }()
	for crows.Next() {
		var c settings.Category
		if err := crows.Scan(&c.Name, &c.Folder, &c.Default); err != nil {
			return settings.Settings{}, fmt.Errorf("store: categories: %w", err)
		}
		set.Categories = append(set.Categories, c)
	}
	if err := crows.Err(); err != nil {
		return settings.Settings{}, fmt.Errorf("store: categories: %w", err)
	}
	return set, nil
}

// writeSettings stores secrets with string(), never through a marshaller,
// because Secret marshals to its mask.
func writeSettings(ctx context.Context, tx *sql.Tx, set settings.Settings) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO settings (id, api_key, cleanup_arr_delete, cleanup_days) VALUES (1, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET api_key = excluded.api_key,
			cleanup_arr_delete = excluded.cleanup_arr_delete, cleanup_days = excluded.cleanup_days`,
		string(set.APIKey), set.Cleanup.ArrDelete, set.Cleanup.Days)
	if err != nil {
		return fmt.Errorf("store: save settings: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM providers`); err != nil {
		return fmt.Errorf("store: save providers: %w", err)
	}
	for i, p := range set.Providers {
		_, err := tx.ExecContext(ctx, `INSERT INTO providers (position, host, port, username, password, connections, grp, pipeline_depth)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			i, p.Host, p.Port, p.User, string(p.Password), p.Connections, p.Group, p.PipelineDepth)
		if err != nil {
			return fmt.Errorf("store: save provider %s: %w", p.Host, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM categories`); err != nil {
		return fmt.Errorf("store: save categories: %w", err)
	}
	for i, c := range set.Categories {
		_, err := tx.ExecContext(ctx, `INSERT INTO categories (position, name, folder, is_default) VALUES (?, ?, ?, ?)`,
			i, c.Name, c.Folder, c.Default)
		if err != nil {
			return fmt.Errorf("store: save category %s: %w", c.Name, err)
		}
	}
	return nil
}
