package http

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	commonv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/common/v1"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
	"github.com/Biniszer/clockwise/services/reports/migrations"
)

var (
	pgURL string
	dbSeq atomic.Int64
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx := context.Background()
	pg, err := postgres.Run(ctx, "postgres:18.6", postgres.BasicWaitStrategies())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = pg.Terminate(ctx) }()
	if pgURL, err = pg.ConnectionString(ctx, "sslmode=disable"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE migrated"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = admin.Close(ctx)
	p, err := pool(ctx, "migrated")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	err = migrations.Up(ctx, p)
	p.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

func pool(ctx context.Context, name string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(pgURL)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Database = name
	return pgxpool.NewWithConfig(ctx, cfg)
}

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
}

func newEnv(t *testing.T) env {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	name := "t" + strconv.FormatInt(dbSeq.Add(1), 10)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE migrated"); err != nil {
		t.Fatal(err)
	}
	_ = admin.Close(ctx)
	p, err := pool(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return env{t: t, pool: p}
}

func pdate(y, m, d int32) *commonv1.Date {
	return &commonv1.Date{Year: y, Month: m, Day: d}
}

func (e env) feed(topic string, key uuid.UUID, msg proto.Message) {
	e.t.Helper()
	ctx := context.Background()
	var payload []byte
	if msg != nil {
		var err error
		if payload, err = proto.Marshal(msg); err != nil {
			e.t.Fatal(err)
		}
	}
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		return store.Handlers()[topic](ctx, tx, []events.Received{{Topic: topic, Key: []byte(key.String()), Payload: payload}})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}
