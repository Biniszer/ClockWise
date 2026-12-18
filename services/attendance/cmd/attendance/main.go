package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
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
	"github.com/Biniszer/clockwise/libs/go/infra/partitions"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/libs/go/infra/telemetry"
	atthttp "github.com/Biniszer/clockwise/services/attendance/internal/http"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
	"github.com/Biniszer/clockwise/services/attendance/migrations"
)

const service = "attendance"

const usage = "usage: attendance serve|migrate|republish [--topic <t>]… [--since <time>|auto]|reset-offsets [--window] <topic>…|offsets"

func main() {
	commands := map[string]func() error{"serve": serve, "migrate": migrate, "republish": republish, "reset-offsets": resetOffsets, "offsets": offsets}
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
	cfg, err := config.Load(service, ":8102", os.LookupEnv)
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
	window, err := partitions.FromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	if err := migrations.Up(ctx, pool); err != nil {
		return err
	}
	return partitions.Ensure(ctx, pool, window, time.Now(), store.PartitionedTables...)
}

func settings() (map[string]string, time.Duration, time.Duration, int, error) {
	values := map[string]string{}
	var problems []string
	for _, n := range []string{"KAFKA_BROKERS", "OIDC_ISSUER", "OIDC_AUDIENCE", "OIDC_JWKS_URL"} {
		if values[n] = strings.TrimSpace(os.Getenv(n)); values[n] == "" {
			problems = append(problems, n+": required")
		}
	}
	duration := func(name string, fallback time.Duration) time.Duration {
		v := strings.TrimSpace(os.Getenv(name))
		if v == "" {
			return fallback
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			problems = append(problems, fmt.Sprintf("%s: %q is not a positive duration like 2m", name, v))
		}
		return d
	}
	drift := duration("ATTENDANCE_DRIFT", store.DefaultDrift)
	multi := duration("ATTENDANCE_MULTI_DEVICE", store.DefaultMultiDevice)
	silence := store.DefaultSilenceHours
	if v := strings.TrimSpace(os.Getenv("ATTENDANCE_DEVICE_SILENCE_HOURS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			problems = append(problems, fmt.Sprintf("ATTENDANCE_DEVICE_SILENCE_HOURS: %q is not a positive number of hours", v))
		}
		silence = n
	}
	if len(problems) > 0 {
		return nil, 0, 0, 0, errors.New("invalid configuration:\n" + strings.Join(problems, "\n"))
	}
	return values, drift, multi, silence, nil
}

func serve() error {
	cfg, err := config.Load(service, ":8102", os.LookupEnv)
	if err != nil {
		return err
	}
	values, drift, multi, silence, err := settings()
	if err != nil {
		return err
	}
	window, err := partitions.FromEnv(os.LookupEnv)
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
	fixed := 1 + len(store.Handlers())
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

	if err := partitions.Ensure(ctx, pool, window, time.Now(), store.PartitionedTables...); err != nil {
		return err
	}
	s := store.New(pool, time.Now, drift, multi)
	s.SilenceHours = silence
	s.Window = window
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
	keys := &auth.KeySet{URL: values["OIDC_JWKS_URL"]}
	kiosk := auth.New(values["OIDC_ISSUER"], values["OIDC_AUDIENCE"], keys, atthttp.DeviceSubject)
	person := auth.New(values["OIDC_ISSUER"], values["OIDC_AUDIENCE"], keys, s.PersonBySubject)
	router := atthttp.NewRouter(s, checks, kiosk, person, time.Now)

	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.HTTPAddr, err)
	}
	slog.Info("listening", "addr", ln.Addr().String(), "instance", cfg.Instance)
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return server.Run(ctx, ln, router, cfg.ShutdownTimeout) })
	g.Go(func() error { return (&events.Relay{Pool: pool, Client: kafka}).Run(ctx) })
	g.Go(func() error { return partitions.Maintain(ctx, pool, window, time.Now, store.PartitionedTables...) })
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

func tooling() (context.Context, context.CancelFunc, *pgxpool.Pool, []string, error) {
	cfg, err := config.Load(service, ":8102", os.LookupEnv)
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

func republish() error {
	ctx, done, pool, brokers, err := tooling()
	if err != nil {
		return err
	}
	defer done()
	return events.RepublishCommand(ctx, pool, brokers, os.Args[2:], store.Sources(), store.EnsureTopics)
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
