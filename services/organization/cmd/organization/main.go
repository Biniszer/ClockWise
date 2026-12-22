package main

import (
	"context"
	"errors"
	"flag"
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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/config"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/libs/go/infra/telemetry"
	"github.com/Biniszer/clockwise/services/organization/gen/access"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	orghttp "github.com/Biniszer/clockwise/services/organization/internal/http"
	"github.com/Biniszer/clockwise/services/organization/internal/idp"
	"github.com/Biniszer/clockwise/services/organization/internal/kafkaaccess"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

const service = "organization"

const usage = "usage: organization serve|migrate|bootstrap --login … --first-name … --last-name … [--email …]|zitadel-setup [--token] [--organization <name> [--service-key-out <file>]] [--out <file>] [--client-out <file>] [--web-origin <url>]…|badge-keys generate|activate <id>|revoke <id>|seed-e2e [--owner-key <file>]|republish [--topic <t>]… [--since <time>|auto]|kafka-access"

func main() {
	commands := map[string]func() error{"serve": serve, "migrate": migrate, "bootstrap": bootstrap, "zitadel-setup": zitadelSetup, "badge-keys": badgeKeys, "seed-e2e": seedE2E, "republish": republish, "kafka-access": kafkaAccess}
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

func env(names ...string) (map[string]string, error) {
	values := make(map[string]string, len(names))
	var missing []string
	for _, n := range names {
		v := strings.TrimSpace(os.Getenv(n))
		if v == "" {
			missing = append(missing, n+": required")
		}
		values[n] = v
	}
	if len(missing) > 0 {
		return nil, errors.New("invalid configuration:\n" + strings.Join(missing, "\n"))
	}
	return values, nil
}

func identityProvider(values map[string]string) (*idp.Zitadel, error) {
	return idp.Load(values["ZITADEL_URL"], values["ZITADEL_KEY_FILE"])
}

func bootstrap() error {
	flags := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	login := flags.String("login", "", "administrator login")
	email := flags.String("email", "", "administrator email (optional)")
	first := flags.String("first-name", "", "administrator first name")
	last := flags.String("last-name", "", "administrator last name")
	if err := flags.Parse(os.Args[2:]); err != nil {
		return err
	}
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
	p, err := store.New(pool, permissions.All, time.Now).Bootstrap(ctx, store.BootstrapInput{Login: *login, FirstName: *first, LastName: *last, Email: *email})
	if err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	fmt.Printf("administrator %s created; the identity provider account is created by organization serve\n", p.ID)
	return nil
}

func identityJobs(ctx context.Context, s *store.Store, provider store.IdentityProvider) error {
	for {
		processed, err := s.ProcessIdentityJob(ctx, provider)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "identity job", "error", err)
		}
		if processed && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func serve() error {
	cfg, err := config.Load(service, ":8101", os.LookupEnv)
	if err != nil {
		return err
	}
	values, err := env("OIDC_ISSUER", "OIDC_AUDIENCE", "OIDC_JWKS_URL", "ZITADEL_URL", "ZITADEL_KEY_FILE", "ORGANIZATION_PUBLIC_URL")
	if err != nil {
		return err
	}
	kafkaConfig, err := events.KafkaFromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	provider, err := identityProvider(values)
	if err != nil {
		return err
	}
	provider.Instance = cfg.Instance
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
	fixed := 1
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

	kafka, err := kafkaConfig.Client()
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
	retention := store.DefaultRetentionYears
	if v := strings.TrimSpace(os.Getenv("RETENTION_YEARS")); v != "" {
		if retention, err = strconv.Atoi(v); err != nil || retention < 1 {
			return fmt.Errorf("invalid configuration:\nRETENTION_YEARS: %q is not a positive number of years", v)
		}
	}
	keys, err := store.ParseBadgeKeys(os.Getenv("ORGANIZATION_BADGE_KEYS"))
	if err != nil {
		return fmt.Errorf("invalid configuration:\nORGANIZATION_BADGE_KEYS: %w", err)
	}
	s := store.New(pool, permissions.All, time.Now).WithRetention(retention).WithBadgeKeys(keys)
	if err := s.CheckBadgeKeys(ctx); err != nil {
		return err
	}
	instanceCA, err := orghttp.InstanceCA(strings.TrimSpace(os.Getenv("ORGANIZATION_INSTANCE_CA_SHA256")))
	if err != nil {
		return fmt.Errorf("invalid configuration:\nORGANIZATION_INSTANCE_CA_SHA256: %w", err)
	}
	authenticator := auth.New(values["OIDC_ISSUER"], values["OIDC_AUDIENCE"], &auth.KeySet{URL: values["OIDC_JWKS_URL"]}, s.PersonBySubject)
	router := orghttp.NewRouter(pool, s, authenticator, orghttp.Pairing{
		Provider: provider, Issuer: values["OIDC_ISSUER"], Project: values["OIDC_AUDIENCE"], PublicURL: values["ORGANIZATION_PUBLIC_URL"],
		InstanceCA: instanceCA, Now: time.Now,
	})
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return server.Run(ctx, ln, router, cfg.ShutdownTimeout) })
	g.Go(func() error { return (&events.Relay{Pool: pool, Client: kafka}).Run(ctx) })
	g.Go(func() error { return identityJobs(ctx, s, provider) })
	g.Go(func() error { return retiredDevices(ctx, s) })
	g.Go(func() error { return upcomingHolidays(ctx, s) })
	g.Go(func() error { return invitedAccounts(ctx, s, provider) })
	err = g.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	slog.Info("stopped")
	return nil
}

const serviceAccount = "organization-service"

func printToken(ctx context.Context, provider *idp.Zitadel, project string) error {
	t, err := provider.TokenFor(ctx, project)
	if err != nil {
		return err
	}
	fmt.Println(t)
	return nil
}

func zitadelSetup() error {
	flags := flag.NewFlagSet("zitadel-setup", flag.ContinueOnError)
	token := flags.Bool("token", false, "print an access token of the adapter account for the project instead")
	out := flags.String("out", "", "write the project id to this file instead of stdout")
	clientOut := flags.String("client-out", "", "write the client id of the web application to this file")
	tenant := flags.String("organization", "", "keep ClockWise in this organization, apart from the instance owner (default: the organization of the key)")
	serviceKeyOut := flags.String("service-key-out", "", "write a new key of the restricted service account to this file (requires --organization)")
	var origins []string
	flags.Func("web-origin", "origin of the web application (repeatable, default http://localhost:4200)", func(v string) error {
		origins = append(origins, v)
		return nil
	})
	if err := flags.Parse(os.Args[2:]); err != nil {
		return err
	}
	if *serviceKeyOut != "" && *tenant == "" {
		return errors.New("--service-key-out requires --organization")
	}
	values, err := env("ZITADEL_URL", "ZITADEL_KEY_FILE")
	if err != nil {
		return err
	}
	provider, err := identityProvider(values)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if audience := os.Getenv("OIDC_AUDIENCE"); *token && audience != "" {
		return printToken(ctx, provider, audience)
	}
	if *tenant != "" {
		if err := provider.EnsureOrganization(ctx, *tenant); err != nil {
			return err
		}
	}
	project, err := provider.EnsureProject(ctx, "ClockWise")
	if err != nil {
		return err
	}
	if *tenant == "" {
		if err := provider.UseJWTAccessTokens(ctx, "organization-adapter"); err != nil {
			return err
		}
	}
	if *token {
		return printToken(ctx, provider, project)
	}
	if err := provider.EnsureInviteTTL(ctx, store.ActivationCodeTTL); err != nil {
		return err
	}
	if *tenant != "" {
		if err := provider.EnsureServiceAccount(ctx, serviceAccount); err != nil {
			return err
		}
	}
	if err := provider.EnsureLoginPolicy(ctx); err != nil {
		return err
	}
	if err := provider.EnsureLockoutPolicy(ctx, 5, 5); err != nil {
		return err
	}
	if err := provider.EnsureBranding(ctx); err != nil {
		return err
	}
	if len(origins) == 0 {
		origins = []string{"http://localhost:4200"}
	}
	client, err := provider.EnsureWebClient(ctx, project, "clockwise-web", origins)
	if err != nil {
		return err
	}
	if *clientOut != "" {
		if err := os.WriteFile(*clientOut, []byte(client), 0o600); err != nil {
			return err
		}
	}
	if *serviceKeyOut != "" {
		key, err := provider.NewServiceKey(ctx, serviceAccount)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*serviceKeyOut, key, 0o600); err != nil {
			return err
		}
	}
	slog.Info("zitadel ready", "project", project, "webClient", client)
	if *out != "" {
		return os.WriteFile(*out, []byte(project), 0o600)
	}
	fmt.Println(project)
	return nil
}

func retiredDevices(ctx context.Context, s *store.Store) error {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if n, err := s.BlockRetiredDevices(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "block retired devices", "error", err)
		} else if n > 0 {
			slog.InfoContext(ctx, "retired devices blocked", "count", n)
		}
	}
}

func invitedAccounts(ctx context.Context, s *store.Store, provider store.IdentityProvider) error {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		if err := s.ActivateInvitedAccounts(ctx, provider); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "activate invited accounts", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func upcomingHolidays(ctx context.Context, s *store.Store) error {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		if err := s.EnsureUpcomingHolidays(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "ensure upcoming holidays", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func badgeKeys() error {
	args := os.Args[2:]
	if len(args) == 1 && args[0] == "generate" {
		id, seed, err := store.GenerateBadgeKey()
		if err != nil {
			return err
		}
		fmt.Printf("%s:%s\n", id, seed)
		return nil
	}
	if len(args) != 2 || args[0] != "activate" && args[0] != "revoke" {
		return errors.New("usage: organization badge-keys generate|activate <id>|revoke <id>")
	}
	id, err := uuid.Parse(args[1])
	if err != nil {
		return fmt.Errorf("badge key id: %w", err)
	}
	cfg, err := config.Load(service, ":8101", os.LookupEnv)
	if err != nil {
		return err
	}
	keys, err := store.ParseBadgeKeys(os.Getenv("ORGANIZATION_BADGE_KEYS"))
	if err != nil {
		return fmt.Errorf("invalid configuration:\nORGANIZATION_BADGE_KEYS: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database pool: %w", err)
	}
	defer pool.Close()
	s := store.New(pool, permissions.All, time.Now).WithBadgeKeys(keys)
	if args[0] == "activate" {
		k, err := s.ActivateBadgeKey(ctx, id)
		if err != nil {
			return err
		}
		fmt.Printf("badge key %s active (version %d)\n", k.ID, k.Version)
		return nil
	}
	k, err := s.RevokeBadgeKey(ctx, id)
	if err != nil {
		return err
	}
	fmt.Printf("badge key %s revoked (version %d)\n", k.ID, k.Version)
	return nil
}

func kafkaAccess() error {
	kafka, err := events.KafkaFromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	table, err := kafkaaccess.Parse([]byte(access.Table))
	if err != nil {
		return err
	}
	passwords := map[string]string{}
	for user := range table {
		passwords[user] = os.Getenv(strings.ToUpper(user) + "_KAFKA_PASSWORD")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	client, err := kafka.Client()
	if err != nil {
		return fmt.Errorf("kafka client: %w", err)
	}
	defer client.Close()
	change, err := kafkaaccess.Apply(ctx, client, table, passwords)
	if err != nil {
		return err
	}
	fmt.Printf("kafka access: %d users, %d grants added, %d removed\n", len(table), change.Created, change.Deleted)
	return nil
}

func republish() error {
	cfg, err := config.Load(service, ":8101", os.LookupEnv)
	if err != nil {
		return err
	}
	kafkaConfig, err := events.KafkaFromEnv(os.LookupEnv)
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
	return events.RepublishCommand(ctx, pool, kafkaConfig, os.Args[2:], store.Sources(), store.EnsureTopics)
}
