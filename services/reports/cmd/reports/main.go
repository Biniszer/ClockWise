package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"golang.org/x/sync/errgroup"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/config"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/libs/go/infra/telemetry"
	"github.com/Biniszer/clockwise/services/reports/internal/files"
	reportshttp "github.com/Biniszer/clockwise/services/reports/internal/http"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
	"github.com/Biniszer/clockwise/services/reports/migrations"
)

const service = "reports"

const usage = "usage: reports serve|migrate|reset-offsets [--window] <topic>…|offsets"

func main() {
	commands := map[string]func() error{"serve": serve, "migrate": migrate, "reset-offsets": resetOffsets, "offsets": offsets}
	if a := argument(); a == "-h" || a == "--help" {
		fmt.Println(usage)
		return
	}
	run, ok := commands[argument()]
	if !ok {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func argument() string {
	if len(os.Args) < 2 {
		return ""
	}
	return os.Args[1]
}

func migrate() error {
	cfg, err := config.Load(service, ":8106", os.LookupEnv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database pool: %w", err)
	}
	defer pool.Close()
	return migrations.Up(ctx, pool)
}

func settings() (map[string]string, error) {
	values := map[string]string{}
	var problems []string
	for _, n := range []string{"KAFKA_BROKERS", "OIDC_ISSUER", "OIDC_AUDIENCE", "OIDC_JWKS_URL"} {
		if values[n] = strings.TrimSpace(os.Getenv(n)); values[n] == "" {
			problems = append(problems, n+": required")
		}
	}
	if len(problems) > 0 {
		return nil, errors.New("invalid configuration:\n" + strings.Join(problems, "\n"))
	}
	return values, nil
}

func serve() error {
	cfg, err := config.Load(service, ":8106", os.LookupEnv)
	if err != nil {
		return err
	}
	values, err := settings()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	shutdownTelemetry, err := telemetry.Setup(ctx, service, cfg.Instance, cfg.OTLPEndpoint)
	if err != nil {
		return err
	}
	defer func() {
		if err := shutdownTelemetry(context.WithoutCancel(ctx)); err != nil {
			slog.Error("flush telemetry", "error", err)
		}
	}()

	budget, limited, err := config.DBConnections(service, os.LookupEnv)
	if err != nil {
		return err
	}
	fixed := 2 + len(store.Handlers())
	poolConfig, err := config.PoolConfig(cfg.DatabaseURL, service, budget, limited, fixed)
	if err != nil {
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("database pool: %w", err)
	}
	slog.Info("database connections", "budget", budget, "pool", poolConfig.MaxConns, "fixed", fixed)
	defer pool.Close()
	brokers := strings.Split(values["KAFKA_BROKERS"], ",")
	kafka, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return fmt.Errorf("kafka client: %w", err)
	}
	defer kafka.Close()
	if err := store.EnsureTopics(ctx, kafka); err != nil {
		slog.Warn("topics not ensured, relay keeps retrying", "error", err)
	}

	var consumers []*events.Consumer
	for topic, handle := range store.Handlers() {
		consumers = append(consumers, &events.Consumer{Pool: pool, Brokers: brokers, Topic: topic, Handle: handle, CopyKeys: store.CopyKeys[topic]})
	}
	checks := map[string]health.Check{
		"database": func(ctx context.Context) error {
			_, err := pool.Exec(ctx, "SELECT 1")
			return err
		},
		"copies": func(ctx context.Context) error {
			for _, c := range consumers {
				if err := c.Check(ctx); err != nil {
					return fmt.Errorf("%s: %w", c.Topic, err)
				}
			}
			return nil
		},
	}
	objects, err := files.FromProcess(cfg.Instance + "-worktime")
	if err != nil {
		return err
	}
	s := store.New(pool, time.Now, objects)
	streams, err := push.MaxStreams("REPORTS_SSE_MAX", os.LookupEnv)
	if err != nil {
		return err
	}
	hub := push.NewHub(pool.Config().ConnConfig, streams)
	keys := &auth.KeySet{URL: values["OIDC_JWKS_URL"]}
	person := auth.New(values["OIDC_ISSUER"], values["OIDC_AUDIENCE"], keys, s.PersonBySubject)
	router := reportshttp.NewRouter(s, checks, person, hub)

	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.HTTPAddr, err)
	}
	slog.Info("listening", "addr", ln.Addr().String(), "instance", cfg.Instance)
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return server.Run(ctx, ln, router, cfg.ShutdownTimeout) })
	g.Go(func() error { return (&events.Relay{Pool: pool, Client: kafka}).Run(ctx) })
	g.Go(func() error { return hub.Run(ctx) })
	g.Go(func() error { return tables(ctx, s) })
	for _, c := range consumers {
		g.Go(func() error { return c.Run(ctx) })
	}
	err = g.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	slog.Info("stopped")
	return nil
}

func tables(ctx context.Context, s *store.Store) error {
	expire := time.NewTicker(time.Hour)
	defer expire.Stop()
	for {
		found, err := s.BuildNext(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "report table", "error", err)
		}
		if found && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-expire.C:
			if n, err := s.Expire(ctx); err != nil {
				slog.ErrorContext(ctx, "report expiry", "error", err)
			} else if n > 0 {
				slog.InfoContext(ctx, "reports expired", "count", n)
			}
		case <-time.After(time.Second):
		}
	}
}

func tooling() (context.Context, context.CancelFunc, *pgxpool.Pool, []string, error) {
	cfg, err := config.Load(service, ":8106", os.LookupEnv)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	brokers := strings.TrimSpace(os.Getenv("KAFKA_BROKERS"))
	if brokers == "" {
		return nil, nil, nil, nil, errors.New("invalid configuration:\nKAFKA_BROKERS: required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		stop()
		return nil, nil, nil, nil, fmt.Errorf("database pool: %w", err)
	}
	return ctx, func() { pool.Close(); stop() }, pool, strings.Split(brokers, ","), nil
}

func resetOffsets() error {
	ctx, done, pool, brokers, err := tooling()
	if err != nil {
		return err
	}
	defer done()
	var consumed []string
	for topic := range store.Handlers() {
		consumed = append(consumed, topic)
	}
	return events.ResetCommand(ctx, pool, brokers, os.Args[2:], consumed)
}

func offsets() error {
	ctx, done, pool, _, err := tooling()
	if err != nil {
		return err
	}
	defer done()
	var consumed []string
	for topic := range store.Handlers() {
		consumed = append(consumed, topic)
	}
	return events.OffsetsCommand(ctx, pool, consumed)
}
