package partitions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type Window struct {
	Years       int
	AheadMonths int
}

var Default = Window{Years: 3, AheadMonths: 3}

func FromEnv(lookup func(string) (string, bool)) (Window, error) {
	w := Default
	var errs []error
	read := func(name string, target *int) {
		v, _ := lookup(name)
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("%s: %q is not a positive integer", name, v))
			return
		}
		*target = n
	}
	read("HOT_DATA_WINDOW_YEARS", &w.Years)
	read("PARTITIONS_AHEAD_MONTHS", &w.AheadMonths)
	if len(errs) > 0 {
		return Window{}, fmt.Errorf("invalid configuration:\n%w", errors.Join(errs...))
	}
	return w, nil
}

func (w Window) Range(now time.Time) (from, to time.Time) {
	now = now.UTC()
	from = time.Date(now.Year()-w.Years, time.January, 1, 0, 0, 0, 0, time.UTC)
	to = time.Date(now.Year(), now.Month()+time.Month(w.AheadMonths)+1, 1, 0, 0, 0, 0, time.UTC)
	return from, to
}

func (w Window) Contains(now, at time.Time) bool {
	from, to := w.Range(now)
	return !at.Before(from) && at.Before(to)
}

type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func Ensure(ctx context.Context, db Querier, w Window, now time.Time, tables ...string) error {
	from, to := w.Range(now)
	for _, t := range tables {
		var created int
		if err := db.QueryRow(ctx, "SELECT ensure_monthly_partitions($1::regclass, $2::date, $3::date)", t, from, to).Scan(&created); err != nil {
			return fmt.Errorf("ensure partitions of %s: %w", t, err)
		}
		if created > 0 {
			slog.Info("monthly partitions created", "table", t, "created", created, "last_month", to.AddDate(0, -1, 0).Format("2006-01"))
		}
	}
	return nil
}

func Maintain(ctx context.Context, db Querier, w Window, now func() time.Time, tables ...string) error {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := Ensure(ctx, db, w, now(), tables...); err != nil {
				slog.Error("partitions not ensured, retrying in an hour", "error", err)
			}
		}
	}
}
