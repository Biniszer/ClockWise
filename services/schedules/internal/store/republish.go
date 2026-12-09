package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

func Sources() []events.Source {
	return []events.Source{{Topic: TopicPlans, Tables: []string{"plan_months"}, Page: plansPage}}
}

func plansPage(ctx context.Context, tx pgx.Tx, since time.Time, after string, limit int) ([]events.Event, string, error) {
	at, k, err := events.ParseCursor(since, after)
	if err != nil {
		return nil, "", err
	}
	employment, month := uuid.Nil, time.Time{}
	if k != "" {
		e, m, ok := strings.Cut(k, ":")
		if !ok {
			return nil, "", fmt.Errorf("cursor %q", after)
		}
		if employment, err = uuid.Parse(e); err != nil {
			return nil, "", fmt.Errorf("cursor %q: %w", after, err)
		}
		if month, err = time.Parse(time.DateOnly, m); err != nil {
			return nil, "", fmt.Errorf("cursor %q: %w", after, err)
		}
	}
	rows, err := db.New(tx).PlanMonthsAfter(ctx, db.PlanMonthsAfterParams{
		AfterChangedAt: at, AfterEmployment: employment, AfterMonth: month, MaxRows: int32(limit), //nolint:gosec
	})
	if err != nil {
		return nil, "", err
	}
	page := make([]events.Event, 0, len(rows))
	last := ""
	for _, r := range rows {
		var published map[string]schedules.Day
		if err := json.Unmarshal(r.Published, &published); err != nil {
			return nil, "", fmt.Errorf("plan %s %s: %w", r.EmploymentID, r.Month.Format("2006-01"), err)
		}
		e, err := monthEvent(r.EmploymentID, r.PersonID, r.Month, published, r.Version)
		if err != nil {
			return nil, "", err
		}
		page = append(page, e)
		last = events.Cursor(r.ChangedAt, r.EmploymentID.String()+":"+r.Month.Format(time.DateOnly))
	}
	return page, last, nil
}

var CopyKeys = map[string]string{
	TopicPersons: `SELECT id::text FROM persons_copy
UNION SELECT person_id::text FROM identities_copy
UNION SELECT person_id::text FROM employments_copy
UNION SELECT DISTINCT person_id::text FROM plan_months`,
	TopicIdentities:  `SELECT person_id::text FROM identities_copy`,
	TopicDepartments: `SELECT id::text FROM departments_copy`,
	TopicEmployments: `SELECT id::text FROM employments_copy
UNION SELECT DISTINCT employment_id::text FROM plan_months`,
	TopicRoles:          `SELECT id::text FROM roles_copy`,
	TopicRoleAssignment: `SELECT id::text FROM role_assignments_copy`,
	TopicHolidays:       `SELECT year::text FROM holidays_copy`,
	TopicAbsences:       `SELECT id::text FROM absences_copy`,
	TopicNorms:          `SELECT employment_id::text || ':' || to_char(from_date, 'YYYY-MM-DD') FROM period_norms_copy`,
}
