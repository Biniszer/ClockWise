package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP, as Zitadel verifies it
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Biniszer/clockwise/libs/go/infra/config"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	"github.com/Biniszer/clockwise/services/organization/internal/idp"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

const e2eInstance = "e2e"

const (
	webLogin  = "e2e-web"
	web2Login = "e2e-web2"
	web3Login = "e2e-web3"
)

var (
	employeeRole = uuid.MustParse("019a3a00-0000-7000-8000-000000000001")
	managerRole  = uuid.MustParse("019a3a00-0000-7000-8000-000000000002")
	hrRole       = uuid.MustParse("019a3a00-0000-7000-8000-000000000003")
)

type e2eWeb struct {
	Login      string    `json:"login"`
	Password   string    `json:"password"`
	TOTPSecret string    `json:"totpSecret"`
	PersonID   uuid.UUID `json:"personId"`
}

type e2eSeed struct {
	DepartmentID uuid.UUID `json:"departmentId"`
	PersonID     uuid.UUID `json:"personId"`
	EmploymentID uuid.UUID `json:"employmentId"`
	BadgeID      uuid.UUID `json:"badgeId"`
	QR           string    `json:"qr"`
	DeviceID     uuid.UUID `json:"deviceId"`
	PairingCode  string    `json:"pairingCode"`
	Web          e2eWeb    `json:"web"`
	Web2         e2eWeb    `json:"web2"`
	Web3         e2eWeb    `json:"web3"`
}

func seedE2E() error {
	cfg, err := config.Load(service, ":8101", os.LookupEnv)
	if err != nil {
		return err
	}
	if cfg.Instance != e2eInstance && os.Getenv("CLOCKWISE_TEST_DATA") != "true" {
		return fmt.Errorf("seed-e2e runs only on instance %q or with CLOCKWISE_TEST_DATA=true, not on %q", e2eInstance, cfg.Instance)
	}
	flags := flag.NewFlagSet("seed-e2e", flag.ContinueOnError)
	secrets := flags.String("secrets", "", "Kubernetes Secrets (kubectl get secret … -o json) with the database owner, the badge keys and the key of the instance owner, who registers the second factor (default: the environment)")
	if err := flags.Parse(os.Args[2:]); err != nil {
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
	owner, badgeSeeds := provider, os.Getenv("ORGANIZATION_BADGE_KEYS")
	poolConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database url: %w", err)
	}
	if *secrets != "" {
		found, err := clusterSecrets(*secrets)
		if err != nil {
			return err
		}
		if owner, err = ownerProvider(values, found["clockwise-owner.json"]); err != nil {
			return err
		}
		badgeSeeds = string(found["keys"])
		poolConfig.ConnConfig.User, poolConfig.ConnConfig.Password = string(found["username"]), string(found["password"])
	}
	keys, err := store.ParseBadgeKeys(badgeSeeds)
	if err != nil {
		return fmt.Errorf("invalid configuration:\nORGANIZATION_BADGE_KEYS: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	pool, err := openPool(ctx, poolConfig, false)
	if err != nil {
		return err
	}
	defer pool.Close()
	s := store.New(pool, permissions.All, time.Now).WithBadgeKeys(keys)
	root, start, err := rootDepartment(ctx, s, time.Now())
	if err != nil {
		return err
	}
	out, err := seed(ctx, s, provider.Subject(), root, start)
	if err != nil {
		return err
	}
	if out.Web, err = webAccount(ctx, s, provider, owner, out.DepartmentID, start, webLogin, "Web", managerRole, hrRole, store.AdministratorRole); err != nil {
		return err
	}
	if _, err := s.SetAccountEmail(ctx, out.Web.PersonID, organization.Some(webLogin+"@clockwise.test")); err != nil {
		return fmt.Errorf("web administrator email: %w", err)
	}
	if out.Web2, err = webAccount(ctx, s, provider, owner, out.DepartmentID, start, web2Login, "Web2", employeeRole); err != nil {
		return err
	}
	if out.Web3, err = webAccount(ctx, s, provider, owner, out.DepartmentID, start, web3Login, "Web3", employeeRole); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

func clusterSecrets(file string) (map[string][]byte, error) {
	raw, err := os.ReadFile(file) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("read secrets: %w", err)
	}
	var list struct {
		Items []struct {
			Data map[string][]byte `json:"data"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("decode secrets: %w", err)
	}
	found := map[string][]byte{}
	for _, item := range list.Items {
		maps.Copy(found, item.Data)
	}
	for _, name := range []string{"clockwise-owner.json", "keys", "username", "password"} {
		if len(found[name]) == 0 {
			return nil, fmt.Errorf("secrets: no %s", name)
		}
	}
	return found, nil
}

func ownerProvider(values map[string]string, key []byte) (*idp.Zitadel, error) {
	file, err := os.CreateTemp("", "owner-*.json")
	if err != nil {
		return nil, fmt.Errorf("owner key: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(key)
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, fmt.Errorf("owner key: %w", err)
	}
	return identityProvider(map[string]string{"ZITADEL_URL": values["ZITADEL_URL"], "ZITADEL_KEY_FILE": file.Name()})
}

func seed(ctx context.Context, s *store.Store, adminSubject string, root uuid.UUID, start organization.Date) (e2eSeed, error) {
	if err := administrator(ctx, s, adminSubject, root, start); err != nil {
		return e2eSeed{}, err
	}
	person, err := s.CreatePerson(ctx, organization.PersonData{FirstName: "E2E", LastName: "Kiosk"})
	if err != nil {
		return e2eSeed{}, fmt.Errorf("create person: %w", err)
	}
	employment, err := employ(ctx, s, person.ID, root, start)
	if err != nil {
		return e2eSeed{}, err
	}
	badge, err := s.IssueBadge(ctx, person.ID, organization.CarrierPlastic)
	if err != nil {
		return e2eSeed{}, fmt.Errorf("issue badge: %w", err)
	}
	device, err := s.CreateDevice(ctx, "E2E kiosk")
	if err != nil {
		return e2eSeed{}, fmt.Errorf("create device: %w", err)
	}
	code, _, err := s.CreatePairingCode(ctx, device.ID)
	if err != nil {
		return e2eSeed{}, fmt.Errorf("create pairing code: %w", err)
	}
	return e2eSeed{
		DepartmentID: root, PersonID: person.ID, EmploymentID: employment, BadgeID: badge.ID, QR: badge.QR,
		DeviceID: device.ID, PairingCode: code,
	}, nil
}

func rootDepartment(ctx context.Context, s *store.Store, now time.Time) (uuid.UUID, organization.Date, error) {
	yesterday := organization.DateOf(now.AddDate(0, 0, -1))
	all, err := s.ListDepartments(ctx)
	if err != nil {
		return uuid.UUID{}, yesterday, fmt.Errorf("list departments: %w", err)
	}
	for _, day := range []organization.Date{yesterday, organization.DateOf(now)} {
		for _, d := range all {
			if parent, ok := d.Axes.Parent.At(day); ok && !parent.Valid {
				return d.ID, day, nil
			}
		}
	}
	d, err := s.CreateDepartment(ctx, "E2E", yesterday, organization.Opt[uuid.UUID]{}, organization.Some("Europe/Warsaw"))
	if err != nil {
		return uuid.UUID{}, yesterday, fmt.Errorf("create root department: %w", err)
	}
	return d.ID, yesterday, nil
}

func administrator(ctx context.Context, s *store.Store, subject string, root uuid.UUID, start organization.Date) error {
	if _, ok, err := s.PersonBySubject(ctx, subject); err != nil || ok {
		return err
	}
	p, err := s.CreatePerson(ctx, organization.PersonData{FirstName: "E2E", LastName: "Administrator"})
	if err != nil {
		return fmt.Errorf("create administrator: %w", err)
	}
	employment, err := employ(ctx, s, p.ID, root, start)
	if err != nil {
		return err
	}
	if _, err := s.CreateRoleAssignment(ctx, employment, store.AdministratorRole, &organization.Scope{Kind: organization.ScopeOrganization}); err != nil {
		return fmt.Errorf("assign administrator role: %w", err)
	}
	if err := s.AddIdentity(ctx, p.ID, subject); err != nil {
		return fmt.Errorf("add administrator identity: %w", err)
	}
	return nil
}

func employ(ctx context.Context, s *store.Store, person, department uuid.UUID, start organization.Date) (uuid.UUID, error) {
	e, _, err := s.CreateEmployment(ctx, store.EmploymentInput{
		PersonID: person, Start: start, DepartmentID: department,
		Fte: organization.Fte{Fraction: organization.Fraction{Numerator: 1, Denominator: 1}},
	})
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("create employment: %w", err)
	}
	return e.ID, nil
}

func webAccount(ctx context.Context, s *store.Store, z, owner *idp.Zitadel, root uuid.UUID, start organization.Date, login, lastName string, roles ...uuid.UUID) (e2eWeb, error) {
	random := make([]byte, 10)
	if _, err := rand.Read(random); err != nil {
		return e2eWeb{}, err
	}
	password := "E2e!" + base32.StdEncoding.EncodeToString(random) + "a1"
	subject, err := z.PasswordUser(ctx, idp.NewUser{Login: login, FirstName: "E2E", LastName: lastName}, password)
	if err != nil {
		return e2eWeb{}, err
	}
	secret, err := owner.RegisterTOTP(ctx, subject, func(secret string) string { return totp(secret, time.Now()) })
	if err != nil {
		return e2eWeb{}, err
	}
	web := e2eWeb{Login: login, Password: password, TOTPSecret: secret}
	if person, ok, err := s.PersonBySubject(ctx, subject); err != nil || ok {
		web.PersonID = person
		if err != nil {
			return web, err
		}
		employments, _, err := s.ListEmployments(ctx, store.EmploymentFilter{PersonID: &person}, store.Page{Limit: 1})
		if err != nil || len(employments) == 0 {
			return web, err
		}
		return web, grantWebRoles(ctx, s, employments[0].ID, roles)
	}
	p, err := s.CreatePerson(ctx, organization.PersonData{FirstName: "E2E", LastName: lastName})
	if err != nil {
		return e2eWeb{}, fmt.Errorf("create web person: %w", err)
	}
	employment, err := employ(ctx, s, p.ID, root, start)
	if err != nil {
		return e2eWeb{}, err
	}
	if err := grantWebRoles(ctx, s, employment, roles); err != nil {
		return e2eWeb{}, err
	}
	if err := s.AddIdentity(ctx, p.ID, subject); err != nil {
		return e2eWeb{}, fmt.Errorf("add web identity: %w", err)
	}
	web.PersonID = p.ID
	return web, nil
}

func totp(secret string, now time.Time) string {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil {
		return ""
	}
	mac := hmac.New(sha1.New, key)
	_ = binary.Write(mac, binary.BigEndian, uint64(now.Unix()/30)) //nolint:gosec
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0xf
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[offset:])&0x7fffffff%1_000_000)
}

func grantWebRoles(ctx context.Context, s *store.Store, employment uuid.UUID, roles []uuid.UUID) error {
	held, _, err := s.ListRoleAssignments(ctx, store.RoleAssignmentFilter{EmploymentID: &employment}, store.Page{Limit: 100})
	if err != nil {
		return fmt.Errorf("list web roles: %w", err)
	}
	for _, role := range roles {
		if slices.ContainsFunc(held, func(a organization.RoleAssignment) bool { return a.RoleID == role }) {
			continue
		}
		scope := organization.ScopeOrganization
		if role == employeeRole {
			scope = organization.ScopeSelf
		}
		if _, err := s.CreateRoleAssignment(ctx, employment, role, &organization.Scope{Kind: scope}); err != nil {
			return fmt.Errorf("assign web role: %w", err)
		}
	}
	return nil
}
