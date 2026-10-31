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

	"github.com/Biniszer/clockwise/libs/go/infra/config"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/libs/go/infra/telemetry"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	orghttp "github.com/Biniszer/clockwise/services/organization/internal/http"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

const service = "organization"

func main() {
	commands := map[string]func() error{"serve": serve, "migrate": migrate}
	run, ok := commands[argument()]
	if !ok {
		fmt.Fprintln(os.Stderr, "usage: organization serve|migrate")
		os.Exit(2)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func argument() string {
	if len(os.Args) != 2 {
		return ""
	}
	return os.Args[1]
}

func migrate() error {
	cfg, err := config.Load(service, ":8101", os.LookupEnv)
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

func brokers() ([]string, error) {
	v := strings.TrimSpace(os.Getenv("KAFKA_BROKERS"))
	if v == "" {
		return nil, errors.New("invalid configuration:\nKAFKA_BROKERS: required")
	}
	return strings.Split(v, ","), nil
}

func serve() error {
	cfg, err := config.Load(service, ":8101", os.LookupEnv)
	if err != nil {
		return err
	}
	seeds, err := brokers()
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

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database pool: %w", err)
	}
	defer pool.Close()

	kafka, err := kgo.NewClient(kgo.SeedBrokers(seeds...))
	if err != nil {
		return fmt.Errorf("kafka client: %w", err)
	}
	defer kafka.Close()
	if err := store.EnsureTopics(ctx, kafka); err != nil {
		slog.Warn("topics not ensured, relay keeps retrying", "error", err)
	}

	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.HTTPAddr, err)
	}
	slog.Info("listening", "addr", ln.Addr().String(), "instance", cfg.Instance)
	router := orghttp.NewRouter(pool, store.New(pool, permissions.All, time.Now))
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return server.Run(ctx, ln, router, cfg.ShutdownTimeout) })
	g.Go(func() error { return (&events.Relay{Pool: pool, Client: kafka}).Run(ctx) })
	err = g.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	slog.Info("stopped")
	return nil
}
