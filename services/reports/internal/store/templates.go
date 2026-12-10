package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/services/reports/gen/db"
	"github.com/Biniszer/clockwise/services/reports/internal/reports"
)

type Template struct {
	ID         uuid.UUID
	Owner      uuid.UUID
	Name       string
	Shared     bool
	Definition reports.Definition
	Version    int64
}

type TemplateInput struct {
	Name       string
	Shared     bool
	Definition reports.Definition
}

func templateOf(r db.Template) (Template, error) {
	t := Template{ID: r.ID, Owner: r.OwnerID, Name: r.Name, Shared: r.Shared, Version: r.Version}
	if err := json.Unmarshal(r.Definition, &t.Definition); err != nil {
		return Template{}, fmt.Errorf("template %s definition: %w", r.ID, err)
	}
	return t, nil
}

func (a access) mayEdit(t db.Template) bool {
	return t.OwnerID == a.actor || (t.Shared && a.holds(PermissionManage))
}

func (a access) mayUse() bool {
	return a.holds(PermissionRun) || a.holds(PermissionManage)
}

func (s *Store) Templates(ctx context.Context, actor uuid.UUID) ([]Template, error) {
	var out []Template
	err := s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		a, err := loadAccess(ctx, q, actor, s.today())
		if err != nil {
			return err
		}
		if !a.mayUse() {
			return ErrForbidden
		}
		rows, err := q.VisibleTemplates(ctx, actor)
		if err != nil {
			return err
		}
		for _, r := range rows {
			t, err := templateOf(r)
			if err != nil {
				return err
			}
			out = append(out, t)
		}
		return nil
	})
	return out, err
}

func (s *Store) Template(ctx context.Context, actor, id uuid.UUID) (Template, error) {
	r, err := db.New(s.pool).GetTemplate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.OwnerID != actor && !r.Shared) {
		return Template{}, ErrNotFound
	}
	if err != nil {
		return Template{}, err
	}
	return templateOf(r)
}

func (s *Store) CreateTemplate(ctx context.Context, actor uuid.UUID, in TemplateInput) (Template, error) {
	if _, err := reports.Compile(in.Definition); err != nil {
		return Template{}, err
	}
	raw, err := json.Marshal(in.Definition)
	if err != nil {
		return Template{}, err
	}
	var out Template
	err = s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		a, err := loadAccess(ctx, q, actor, s.today())
		if err != nil {
			return err
		}
		if !a.mayUse() || (in.Shared && !a.holds(PermissionManage)) {
			return ErrForbidden
		}
		r, err := q.InsertTemplate(ctx, db.InsertTemplateParams{ID: uuid.Must(uuid.NewV7()), OwnerID: actor, Name: in.Name,
			Shared: in.Shared, Definition: raw})
		if err != nil {
			return err
		}
		out, err = templateOf(r)
		return err
	})
	return out, err
}

func (s *Store) editable(ctx context.Context, q *db.Queries, actor, id uuid.UUID) (access, db.Template, error) {
	r, err := q.GetTemplate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.OwnerID != actor && !r.Shared) {
		return access{}, db.Template{}, ErrNotFound
	}
	if err != nil {
		return access{}, db.Template{}, err
	}
	a, err := loadAccess(ctx, q, actor, s.today())
	if err != nil {
		return access{}, db.Template{}, err
	}
	if !a.mayEdit(r) {
		return access{}, db.Template{}, ErrForbidden
	}
	return a, r, nil
}

func (s *Store) UpdateTemplate(ctx context.Context, actor, id uuid.UUID, expected int64, in TemplateInput) (Template, error) {
	if _, err := reports.Compile(in.Definition); err != nil {
		return Template{}, err
	}
	raw, err := json.Marshal(in.Definition)
	if err != nil {
		return Template{}, err
	}
	var out Template
	err = s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		a, current, err := s.editable(ctx, q, actor, id)
		if err != nil {
			return err
		}
		if in.Shared && !current.Shared && !a.holds(PermissionManage) {
			return ErrForbidden
		}
		r, err := q.UpdateTemplate(ctx, db.UpdateTemplateParams{ID: id, Name: in.Name, Shared: in.Shared, Definition: raw, Expected: expected})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStaleVersion
		}
		if err != nil {
			return err
		}
		out, err = templateOf(r)
		return err
	})
	return out, err
}

func (s *Store) DeleteTemplate(ctx context.Context, actor, id uuid.UUID, expected int64) error {
	return s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		if _, _, err := s.editable(ctx, q, actor, id); err != nil {
			return err
		}
		n, err := q.DeleteTemplate(ctx, db.DeleteTemplateParams{ID: id, Expected: expected})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrStaleVersion
		}
		return nil
	})
}
