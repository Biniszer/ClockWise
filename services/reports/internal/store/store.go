package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Biniszer/clockwise/services/reports/gen/db"
	"github.com/Biniszer/clockwise/services/reports/internal/files"
)

var (
	ErrForbidden    = errors.New("forbidden")
	ErrNotFound     = errors.New("not found")
	ErrStaleVersion = errors.New("stale version")
)

type Store struct {
	pool      *pgxpool.Pool
	now       func() time.Time
	files     *files.Store
	exporting chan struct{}
}

func New(pool *pgxpool.Pool, now func() time.Time, f *files.Store) *Store {
	return &Store{pool: pool, now: now, files: f, exporting: make(chan struct{}, MaxExports)}
}

func (s *Store) today() time.Time {
	n := s.now().UTC()
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
}

func (s *Store) PersonBySubject(ctx context.Context, subject string) (uuid.UUID, bool, error) {
	ids, err := db.New(s.pool).PersonBySubject(ctx, subject)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("identity of %q: %w", subject, err)
	}
	if len(ids) != 1 {
		return uuid.Nil, false, nil
	}
	return ids[0], true, nil
}

func (s *Store) inTx(ctx context.Context, fn func(tx pgx.Tx, q *db.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx, db.New(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}
