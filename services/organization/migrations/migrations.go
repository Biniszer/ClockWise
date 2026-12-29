package migrations

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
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
			goose.NewGoMigration(16, &goose.GoFunc{RunTx: publishAssignments}, nil),
		))
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := fullAdministrator(ctx, db); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, grants); err != nil {
		return fmt.Errorf("grants of %s and %s: %w", APIRole, AccessRole, err)
	}
	return nil
}

func publishAssignments(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, employment_id, person_id, role_id, scope, version FROM role_assignments ORDER BY id`)
	if err != nil {
		return fmt.Errorf("load role assignments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var all []organization.RoleAssignment
	for rows.Next() {
		var (
			a     organization.RoleAssignment
			scope []byte
		)
		if err := rows.Scan(&a.ID, &a.EmploymentID, &a.PersonID, &a.RoleID, &scope, &a.Version); err != nil {
			return fmt.Errorf("scan role assignment: %w", err)
		}
		if err := json.Unmarshal(scope, &a.Scope); err != nil {
			return fmt.Errorf("decode role assignment %s: %w", a.ID, err)
		}
		all = append(all, a)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load role assignments: %w", err)
	}
	for _, a := range all {
		e, err := store.RoleAssignmentEvent(a)
		if err != nil {
			return err
		}
		if err := enqueue(ctx, tx, e); err != nil {
			return err
		}
	}
	return nil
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
		if err := publishRole(ctx, tx, r); err != nil {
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
	return publishRole(ctx, tx, r)
}

func publishRole(ctx context.Context, tx *sql.Tx, r organization.Role) error {
	e, err := store.RoleEvent(r)
	if err != nil {
		return err
	}
	return enqueue(ctx, tx, e)
}

func enqueue(ctx context.Context, tx *sql.Tx, e events.Event) error {
	var split bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('access.outbox') IS NOT NULL`).Scan(&split); err != nil {
		return fmt.Errorf("find outbox: %w", err)
	}
	table := "public.outbox"
	if split {
		table = "access.outbox"
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO `+table+` (topic, key, ce_id, ce_type, ce_source, payload) VALUES ($1, $2, $3, $4, $5, $6)`,
		e.Topic, e.Key, e.ID, e.Type, e.Source, e.Payload); err != nil {
		return fmt.Errorf("publish %s: %w", e.Topic, err)
	}
	return nil
}
