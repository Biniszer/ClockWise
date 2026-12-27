package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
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
	"github.com/Biniszer/clockwise/services/organization/internal/mail"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

const (
	service       = "organization"
	accessService = "organization-access"
)

const usage = "usage: organization serve|serve-access|migrate|bootstrap --login … --first-name … --last-name … --email …|recover --login …|mail-test [--to …]|zitadel-setup [--token] [--organization <name> [--service-key-out <file>]] [--out <file>] [--client-out <file>] [--web-origin <url>]…|badge-keys generate|activate <id>|revoke <id>|seed-e2e [--secrets <file>]|republish [--topic <t>]… [--since <time>|auto]|republish-access [--topic <t>]… [--since <time>|auto]|kafka-access"

func main() {
	commands := map[string]func() error{"serve": serve, "serve-access": serveAccess, "migrate": migrate, "bootstrap": bootstrap, "recover": recoverAccess, "mail-test": mailTest, "zitadel-setup": zitadelSetup, "badge-keys": badgeKeys, "seed-e2e": seedE2E, "republish": republish(false), "republish-access": republish(true), "kafka-access": kafkaAccess}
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
	z, err := idp.Load(values["ZITADEL_URL"], values["ZITADEL_KEY_FILE"])
	if err != nil {
		return nil, err
	}
	z.InternalURL = strings.TrimSpace(os.Getenv("ZITADEL_INTERNAL_URL"))
	return z, nil
}

func bootstrap() error {
	flags := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	login := flags.String("login", "", "administrator login")
	email := flags.String("email", "", "administrator email for mails about sensitive operations")
	first := flags.String("first-name", "", "administrator first name")
	last := flags.String("last-name", "", "administrator last name")
	if err := flags.Parse(os.Args[2:]); err != nil {
		return err
	}
	return issueServerCode(func(ctx context.Context, s *store.Store) (organization.Person, error) {
		return s.Bootstrap(ctx, store.BootstrapInput{Login: *login, FirstName: *first, LastName: *last, Email: *email})
	})
}

func recoverAccess() error {
	flags := flag.NewFlagSet("recover", flag.ContinueOnError)
	login := flags.String("login", "", "login of an administrator who lost access; the old password and second factor stop working")
	if err := flags.Parse(os.Args[2:]); err != nil {
		return err
	}
	return issueServerCode(func(ctx context.Context, s *store.Store) (organization.Person, error) {
		return s.RecoverLogin(ctx, *login)
	})
}

func issueServerCode(prepare func(context.Context, *store.Store) (organization.Person, error)) error {
	cfg, err := config.Load(service, ":8101", os.LookupEnv)
	if err != nil {
		return err
	}
	values, err := env("ZITADEL_URL", "ZITADEL_KEY_FILE")
	if err != nil {
		return err
	}
	provider, err := identityProvider(values)
	if err != nil {
		return err
	}
	provider.Instance = cfg.Instance
	sender, err := mail.FromEnv(os.LookupEnv)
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
	s := store.New(pool, permissions.All, time.Now).WithMail(sender != nil, cfg.Instance)
	p, err := prepare(ctx, s)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	code, err := s.ServerCode(ctx, p.ID, provider)
	if err != nil {
		return fmt.Errorf("the administrator is saved, but there is no code yet; run: organization recover --login %s: %w", p.Login.Value, err)
	}
	fmt.Printf("administrator: %s\nactivation code: %s\nopen: %s\nvalid until: %s, works once\n", p.Login.Value, code.Code, code.URL, code.ExpiresAt.UTC().Format("2006-01-02 15:04 MST"))
	return nil
}

func mailTest() error {
	flags := flag.NewFlagSet("mail-test", flag.ContinueOnError)
	to := flags.String("to", "", "recipient (default: the sender address)")
	if err := flags.Parse(os.Args[2:]); err != nil {
		return err
	}
	sender, err := mail.FromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	if sender == nil {
		fmt.Println("mails are turned off: administrators get no mail about sensitive operations")
		return nil
	}
	if *to == "" {
		*to = sender.From()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := sender.Send(ctx, mail.Message{
		ID: uuid.NewString(), To: *to, Subject: "[ClockWise " + os.Getenv("CLOCKWISE_INSTANCE") + "] Wiadomość próbna", Date: time.Now(),
		Body: "To wiadomość próbna z instalacji ClockWise. Powiadomienia o operacjach wrażliwych działają.\n",
	}); err != nil {
		return fmt.Errorf("test mail: %w", err)
	}
	fmt.Printf("test mail sent to %s\n", *to)
	return nil
}

func identityJobs(ctx context.Context, s *store.Store, provider store.IdentityProvider) error {
	for {
		if err := s.RevokeDeletedPersons(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "revoke access of deleted persons", "error", err)
		}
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

type process struct {
	name    string
	addr    string
	topics  []string
	access  bool
	prepare func(ctx context.Context, cfg config.Base, pool *pgxpool.Pool) (http.Handler, []func(context.Context) error, error)
}

func openPool(ctx context.Context, cfg *pgxpool.Config, access bool) (*pgxpool.Pool, error) {
	if access {
		cfg.ConnConfig.RuntimeParams["search_path"] = "access,public"
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("database pool: %w", err)
	}
	return pool, nil
}

func (p process) run() error {
	cfg, err := config.Load(service, p.addr, os.LookupEnv)
	if err != nil {
		return err
	}
	kafkaConfig, err := events.KafkaFromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	shutdownTelemetry, err := telemetry.Setup(ctx, p.name, cfg.Instance, cfg.OTLPEndpoint)
	if err != nil {
		return err
	}
	defer func() {
		if err := shutdownTelemetry(context.WithoutCancel(ctx)); err != nil {
			slog.Error("flush telemetry", "error", err)
		}
	}()

	budget, limited, err := config.DBConnections(strings.ReplaceAll(p.name, "-", "_"), os.LookupEnv)
	if err != nil {
		return err
	}
	fixed := 1
	poolConfig, err := config.PoolConfig(cfg.DatabaseURL, p.name, budget, limited, fixed)
	if err != nil {
		return err
	}
	pool, err := openPool(ctx, poolConfig, p.access)
	if err != nil {
		return err
	}
	slog.Info("database connections", "budget", budget, "pool", poolConfig.MaxConns, "fixed", fixed)
	defer pool.Close()

	kafka, err := kafkaConfig.Client()
	if err != nil {
		return fmt.Errorf("kafka client: %w", err)
	}
	defer kafka.Close()
	if err := store.EnsureTopics(p.topics)(ctx, kafka); err != nil {
		slog.Warn("topics not ensured, relay keeps retrying", "error", err)
	}
	router, jobs, err := p.prepare(ctx, cfg, pool)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.HTTPAddr, err)
	}
	slog.Info("listening", "addr", ln.Addr().String(), "instance", cfg.Instance)
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return server.Run(ctx, ln, router, cfg.ShutdownTimeout) })
	g.Go(func() error { return (&events.Relay{Pool: pool, Client: kafka}).Run(ctx) })
	for _, job := range jobs {
		g.Go(func() error { return job(ctx) })
	}
	err = g.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	slog.Info("stopped")
	return nil
}

func authenticator(s *store.Store) (*auth.Authenticator, map[string]string, error) {
	values, err := env("OIDC_ISSUER", "OIDC_AUDIENCE", "OIDC_JWKS_URL")
	if err != nil {
		return nil, nil, err
	}
	return auth.New(values["OIDC_ISSUER"], values["OIDC_AUDIENCE"], &auth.KeySet{URL: values["OIDC_JWKS_URL"]}, s.PersonBySubject), values, nil
}

func serve() error {
	return process{name: service, addr: ":8101", topics: store.Topics, prepare: prepareAPI}.run()
}

func prepareAPI(ctx context.Context, _ config.Base, pool *pgxpool.Pool) (http.Handler, []func(context.Context) error, error) {
	retention := store.DefaultRetentionYears
	if v := strings.TrimSpace(os.Getenv("RETENTION_YEARS")); v != "" {
		var err error
		if retention, err = strconv.Atoi(v); err != nil || retention < 1 {
			return nil, nil, fmt.Errorf("invalid configuration:\nRETENTION_YEARS: %q is not a positive number of years", v)
		}
	}
	keys, err := store.ParseBadgeKeys(os.Getenv("ORGANIZATION_BADGE_KEYS"))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid configuration:\nORGANIZATION_BADGE_KEYS: %w", err)
	}
	s := store.New(pool, permissions.All, time.Now).WithRetention(retention).WithBadgeKeys(keys)
	if err := s.CheckBadgeKeys(ctx); err != nil {
		return nil, nil, err
	}
	guard, _, err := authenticator(s)
	if err != nil {
		return nil, nil, err
	}
	return orghttp.NewRouter(pool, s, guard), []func(context.Context) error{
		every(24*time.Hour, "ensure upcoming holidays", s.EnsureUpcomingHolidays),
		every(5*time.Second, "finish deletions", s.FinishDeletions),
	}, nil
}

func serveAccess() error {
	return process{name: accessService, addr: ":8107", topics: store.AccessTopics, access: true, prepare: prepareAccess}.run()
}

func prepareAccess(ctx context.Context, cfg config.Base, pool *pgxpool.Pool) (http.Handler, []func(context.Context) error, error) {
	values, err := env("ZITADEL_URL", "ZITADEL_KEY_FILE", "ORGANIZATION_PUBLIC_URL", "OIDC_CLIENT_ID")
	if err != nil {
		return nil, nil, err
	}
	provider, err := identityProvider(values)
	if err != nil {
		return nil, nil, err
	}
	provider.Instance = cfg.Instance
	instanceCA, err := orghttp.InstanceCA(strings.TrimSpace(os.Getenv("ORGANIZATION_INSTANCE_CA_SHA256")))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid configuration:\nORGANIZATION_INSTANCE_CA_SHA256: %w", err)
	}
	sender, err := mail.FromEnv(os.LookupEnv)
	if err != nil {
		return nil, nil, err
	}
	s := store.New(pool, permissions.All, time.Now).WithMail(sender != nil, cfg.Instance)
	if err := s.RecordMailSetting(ctx); err != nil {
		return nil, nil, err
	}
	guard, oidc, err := authenticator(s)
	if err != nil {
		return nil, nil, err
	}
	router := orghttp.NewAccessRouter(pool, s, guard, orghttp.Pairing{
		Provider: provider, Issuer: oidc["OIDC_ISSUER"], Project: oidc["OIDC_AUDIENCE"], PublicURL: values["ORGANIZATION_PUBLIC_URL"],
		InstanceCA: instanceCA, Now: time.Now,
		Logins: auth.NewLoginVerifier(oidc["OIDC_ISSUER"], values["OIDC_CLIENT_ID"], &auth.KeySet{URL: oidc["OIDC_JWKS_URL"]}),
	})
	jobs := []func(context.Context) error{
		func(ctx context.Context) error { return identityJobs(ctx, s, provider) },
		every(time.Minute, "block retired devices", func(ctx context.Context) error {
			n, err := s.BlockRetiredDevices(ctx)
			if n > 0 {
				slog.InfoContext(ctx, "retired devices blocked", "count", n)
			}
			return err
		}),
		every(time.Minute, "expire access requests", s.ExpireRequests),
		every(5*time.Minute, "activate invited accounts", func(ctx context.Context) error { return s.ActivateInvitedAccounts(ctx, provider) }),
		every(time.Minute, "revoke expired codes", func(ctx context.Context) error { return s.RevokeExpiredCodes(ctx, provider) }),
	}
	if sender != nil {
		jobs = append(jobs, every(10*time.Second, "send mails", func(ctx context.Context) error { return s.SendMails(ctx, sender.Send) }))
	}
	return router, jobs, nil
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

func every(interval time.Duration, name string, job func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			if err := job(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, name, "error", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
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
		passwords[user] = os.Getenv(strings.ToUpper(strings.ReplaceAll(user, "-", "_")) + "_KAFKA_PASSWORD")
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

func republish(access bool) func() error {
	return func() error {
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
		poolConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
		if err != nil {
			return fmt.Errorf("database url: %w", err)
		}
		pool, err := openPool(ctx, poolConfig, access)
		if err != nil {
			return err
		}
		defer pool.Close()
		sources, topics := store.Sources(), store.Topics
		if access {
			sources, topics = store.AccessSources(), store.AccessTopics
		}
		return events.RepublishCommand(ctx, pool, kafkaConfig, os.Args[2:], sources, store.EnsureTopics(topics))
	}
}
