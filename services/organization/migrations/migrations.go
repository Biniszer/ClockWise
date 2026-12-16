package migrations

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

//go:embed *.sql
var files embed.FS

func Up(ctx context.Context, pool *pgxpool.Pool) error {
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, files,
		goose.WithGoMigrations(
			goose.NewGoMigration(2, &goose.GoFunc{RunTx: starterRoles}, nil),
			goose.NewGoMigration(5, &goose.GoFunc{RunTx: addPermissions(readAdditions)}, nil),
			goose.NewGoMigration(7, &goose.GoFunc{RunTx: addPermissions(badgeAdditions)}, nil),
			goose.NewGoMigration(10, &goose.GoFunc{RunTx: offPlanApproval}, nil),
		))
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return fullAdministrator(ctx, db)
}

func fullAdministrator(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin administrator sync: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := changeStarter(ctx, tx, StarterRoles[3].ID, func([]string) []string { return permissions.All }); err != nil {
		return err
	}
	return tx.Commit()
}

var StarterRoles = []struct {
	ID          uuid.UUID
	Name        string
	Permissions []string
}{
	{uuid.MustParse("019a3a00-0000-7000-8000-000000000001"), "Pracownik", []string{"attendance_event.correct_own"}},
	{uuid.MustParse("019a3a00-0000-7000-8000-000000000002"), "Kierownik", manager},
	{uuid.MustParse("019a3a00-0000-7000-8000-000000000003"), "Kadry", append(append([]string{}, manager...),
		"person.manage", "employment.manage", "period.close", "period.reopen", "time_bank.assign",
		"schedule.publish", "absence.enter", "leave_entitlement.manage", "export.run")},
	{uuid.MustParse("019a3a00-0000-7000-8000-000000000004"), "Administrator", permissions.All},
}

var manager = []string{
	"attendance_event.correct", "correction_request.approve", "settlement.approve", "schedule.edit",
	"absence.approve", "report.run",
}

func starterRoles(ctx context.Context, tx *sql.Tx) error {
	for _, s := range StarterRoles {
		r, err := organization.NewRole(s.ID, s.Name, s.Permissions, permissions.All)
		if err != nil {
			return fmt.Errorf("starter role %s: %w", s.Name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO roles (id, name, permissions, version) VALUES ($1, $2, $3, $4)`,
			r.ID, r.Name, r.Permissions, r.Version); err != nil {
			return fmt.Errorf("insert starter role %s: %w", s.Name, err)
		}
		if err := enqueue(ctx, tx, r); err != nil {
			return err
		}
	}
	return nil
}

var readAdditions = map[uuid.UUID][]string{
	StarterRoles[1].ID: {"person.read", "measures.read"},
	StarterRoles[2].ID: {"person.read", "person.delete", "measures.read"},
	StarterRoles[3].ID: permissions.All,
}

var badgeAdditions = map[uuid.UUID][]string{
	StarterRoles[2].ID: {"badge.manage"},
	StarterRoles[3].ID: permissions.All,
}

var offPlanAdditions = map[uuid.UUID][]string{
	StarterRoles[2].ID: {"off_plan.approve"},
	StarterRoles[3].ID: permissions.All,
}

func addPermissions(roles map[uuid.UUID][]string) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		return grantStarter(ctx, tx, roles)
	}
}

func offPlanApproval(ctx context.Context, tx *sql.Tx) error {
	if err := grantStarter(ctx, tx, offPlanAdditions); err != nil {
		return err
	}
	return changeStarter(ctx, tx, StarterRoles[0].ID, func(current []string) []string {
		return slices.DeleteFunc(slices.Clone(current), func(p string) bool { return p == "attendance_event.correct_own" })
	})
}

func grantStarter(ctx context.Context, tx *sql.Tx, roles map[uuid.UUID][]string) error {
	for id, additions := range roles {
		if err := changeStarter(ctx, tx, id, func(current []string) []string {
			return append(slices.Clone(current), additions...)
		}); err != nil {
			return err
		}
	}
	return nil
}

func changeStarter(ctx context.Context, tx *sql.Tx, id uuid.UUID, change func([]string) []string) error {
	var (
		name    string
		current []string
		version int64
	)
	err := tx.QueryRowContext(ctx, `SELECT name, permissions, version FROM roles WHERE id = $1`, id).
		Scan(&name, pgtype.NewMap().SQLScanner(&current), &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load starter role %s: %w", id, err)
	}
	r, err := organization.NewRole(id, name, change(current), permissions.All)
	if err != nil {
		return fmt.Errorf("starter role %s: %w", name, err)
	}
	if slices.Equal(r.Permissions, current) {
		return nil
	}
	r.Version = version + 1
	if _, err := tx.ExecContext(ctx, `UPDATE roles SET permissions = $2, version = $3 WHERE id = $1`,
		r.ID, r.Permissions, r.Version); err != nil {
		return fmt.Errorf("update starter role %s: %w", name, err)
	}
	return enqueue(ctx, tx, r)
}

func enqueue(ctx context.Context, tx *sql.Tx, r organization.Role) error {
	e, err := store.RoleEvent(r)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO outbox (topic, key, ce_id, ce_type, ce_source, payload) VALUES ($1, $2, $3, $4, $5, $6)`,
		e.Topic, e.Key, e.ID, e.Type, e.Source, e.Payload); err != nil {
		return fmt.Errorf("publish role %s: %w", r.Name, err)
	}
	return nil
}
