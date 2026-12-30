package idp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	mobynet "github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

type zitadelEnv struct {
	url     string
	adapter *Zitadel
	project string
}

var (
	zitadelOnce sync.Once
	zitadelRun  zitadelEnv
	zitadelErr  error
)

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func startZitadel(ctx context.Context, dir string) (zitadelEnv, error) {
	nw, err := network.New(ctx)
	if err != nil {
		return zitadelEnv{}, err
	}
	if _, err := postgres.Run(ctx, "postgres:18.6", postgres.WithUsername("postgres"), postgres.WithPassword("postgres"),
		postgres.BasicWaitStrategies(), network.WithNetwork([]string{"db"}, nw)); err != nil {
		return zitadelEnv{}, err
	}
	port, err := freePort()
	if err != nil {
		return zitadelEnv{}, err
	}
	if err := os.Chmod(dir, 0o777); err != nil { //nolint:gosec
		return zitadelEnv{}, err
	}
	if _, err := testcontainers.Run(ctx, "ghcr.io/zitadel/zitadel:v4.23.2",
		network.WithNetwork([]string{"zitadel"}, nw),
		testcontainers.WithCmd("start-from-init", "--masterkeyFromEnv"),
		testcontainers.WithEnv(map[string]string{
			"ZITADEL_MASTERKEY":                                  "0123456789abcdef0123456789abcdef",
			"ZITADEL_EXTERNALDOMAIN":                             "localhost",
			"ZITADEL_EXTERNALPORT":                               fmt.Sprint(port),
			"ZITADEL_EXTERNALSECURE":                             "false",
			"ZITADEL_TLS_ENABLED":                                "false",
			"ZITADEL_DATABASE_POSTGRES_HOST":                     "db",
			"ZITADEL_DATABASE_POSTGRES_PORT":                     "5432",
			"ZITADEL_DATABASE_POSTGRES_DATABASE":                 "zitadel",
			"ZITADEL_DATABASE_POSTGRES_USER_USERNAME":            "zitadel",
			"ZITADEL_DATABASE_POSTGRES_USER_PASSWORD":            "zitadel",
			"ZITADEL_DATABASE_POSTGRES_USER_SSL_MODE":            "disable",
			"ZITADEL_DATABASE_POSTGRES_ADMIN_USERNAME":           "postgres",
			"ZITADEL_DATABASE_POSTGRES_ADMIN_PASSWORD":           "postgres",
			"ZITADEL_DATABASE_POSTGRES_ADMIN_SSL_MODE":           "disable",
			"ZITADEL_FIRSTINSTANCE_MACHINEKEYPATH":               "/machinekey/organization.json",
			"ZITADEL_FIRSTINSTANCE_ORG_MACHINE_MACHINE_USERNAME": "organization-adapter",
			"ZITADEL_FIRSTINSTANCE_ORG_MACHINE_MACHINE_NAME":     "organization-adapter",
			"ZITADEL_FIRSTINSTANCE_ORG_MACHINE_MACHINEKEY_TYPE":  "1",
		}),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.Binds = append(hc.Binds, dir+":/machinekey")
			hc.PortBindings = mobynet.PortMap{mobynet.MustParsePort("8080/tcp"): {{HostPort: fmt.Sprint(port)}}}
		}),
		testcontainers.WithWaitStrategyAndDeadline(4*time.Minute, wait.ForHTTP("/debug/ready").WithPort("8080/tcp")),
	); err != nil {
		return zitadelEnv{}, err
	}
	base := fmt.Sprintf("http://localhost:%d", port)
	keyFile := filepath.Join(dir, "organization.json")
	for i := 0; i < 60; i++ {
		if _, err := os.Stat(keyFile); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	adapter, err := Load(base, keyFile)
	if err != nil {
		return zitadelEnv{}, err
	}
	var project string
	for i := 0; i < 60; i++ {
		if project, err = adapter.EnsureProject(ctx, "ClockWise"); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return zitadelEnv{}, err
	}
	adapter.Instance = "test"
	return zitadelEnv{url: base, adapter: adapter, project: project}, nil
}

func zitadel(t *testing.T) zitadelEnv {
	t.Helper()
	zitadelOnce.Do(func() {
		dir, err := os.MkdirTemp("", "zitadel-key-")
		if err != nil {
			zitadelErr = err
			return
		}
		zitadelRun, zitadelErr = startZitadel(context.Background(), dir)
	})
	if zitadelErr != nil {
		t.Fatal(zitadelErr)
	}
	return zitadelRun
}

func kioskKey(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func (z zitadelEnv) kioskToken(ctx context.Context, subject, keyID string, key *rsa.PrivateKey) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", keyID))
	if err != nil {
		return "", err
	}
	now := time.Now()
	assertion, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: subject, Subject: subject, Audience: jwt.Audience{z.url},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Hour)),
	}).Serialize()
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
		"scope":      {"openid urn:zitadel:iam:org:project:id:" + z.project + ":aud"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, z.url+"/oauth/v2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		return "", fmt.Errorf("token refused (%d): %s", resp.StatusCode, out.Error)
	}
	return out.AccessToken, nil
}

func (z zitadelEnv) verify(t *testing.T, token string) jwt.Claims {
	t.Helper()
	resp, err := http.Get(z.url + "/oauth/v2/keys") //nolint:noctx
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var keys jose.JSONWebKeySet
	if err := json.NewDecoder(resp.Body).Decode(&keys); err != nil {
		t.Fatal(err)
	}
	parsed, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		t.Fatalf("access token is not a JWT: %v", err)
	}
	var claims jwt.Claims
	if err := parsed.Claims(keys, &claims); err != nil {
		t.Fatalf("access token signature: %v", err)
	}
	return claims
}

func TestZ01PairedDeviceGetsAJWTWithItsSubjectAndTheProjectAudience(t *testing.T) {
	z := zitadel(t)
	ctx := context.Background()
	device := uuid.Must(uuid.NewV7()).String()
	for range 2 {
		if err := z.adapter.CreateMachineUser(ctx, device, "Kiosk A"); err != nil {
			t.Fatal(err)
		}
	}
	key, public := kioskKey(t)
	keyID, err := z.adapter.AddMachineKey(ctx, device, public)
	if err != nil {
		t.Fatal(err)
	}
	var token string
	for range 50 {
		if token, err = z.kioskToken(ctx, device, keyID, key); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	claims := z.verify(t, token)
	if claims.Subject != device || !slices.Contains(claims.Audience, z.project) || claims.Issuer != z.url {
		t.Fatalf("claims = %+v, want sub %s, aud %s, iss %s", claims, device, z.project, z.url)
	}
}

func TestZ02PairingAgainInvalidatesTheOldKey(t *testing.T) {
	z := zitadel(t)
	ctx := context.Background()
	device := uuid.Must(uuid.NewV7()).String()
	if err := z.adapter.CreateMachineUser(ctx, device, "Kiosk B"); err != nil {
		t.Fatal(err)
	}
	oldKey, oldPublic := kioskKey(t)
	oldID, err := z.adapter.AddMachineKey(ctx, device, oldPublic)
	if err != nil {
		t.Fatal(err)
	}
	newKey, newPublic := kioskKey(t)
	newID, err := z.adapter.AddMachineKey(ctx, device, newPublic)
	if err != nil {
		t.Fatal(err)
	}
	other := uuid.Must(uuid.NewV7()).String()
	if err := z.adapter.CreateMachineUser(ctx, other, "Kiosk B2"); err != nil {
		t.Fatal(err)
	}
	otherKey, otherPublic := kioskKey(t)
	otherID, err := z.adapter.AddMachineKey(ctx, other, otherPublic)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := z.adapter.RemoveOtherMachineKeys(ctx, device, newID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := z.kioskToken(ctx, other, otherID, otherKey); err != nil {
		t.Fatalf("key of another device removed: %v", err)
	}
	if _, err := z.kioskToken(ctx, device, oldID, oldKey); err == nil {
		t.Fatal("old key still gets tokens")
	}
	if _, err := z.kioskToken(ctx, device, newID, newKey); err != nil {
		t.Fatal(err)
	}
}

func TestZ03DeactivatedDeviceGetsNoToken(t *testing.T) {
	z := zitadel(t)
	ctx := context.Background()
	device := uuid.Must(uuid.NewV7()).String()
	if err := z.adapter.CreateMachineUser(ctx, device, "Kiosk C"); err != nil {
		t.Fatal(err)
	}
	key, public := kioskKey(t)
	keyID, err := z.adapter.AddMachineKey(ctx, device, public)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := z.adapter.DeactivateUser(ctx, device); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := z.kioskToken(ctx, device, keyID, key); err == nil {
		t.Fatal("deactivated device still gets tokens")
	}
}

func TestInternalAddressReachesTheInstanceOfThePublicOne(t *testing.T) {
	t.Parallel()
	z := zitadel(t)
	public := z.adapter
	internal := &Zitadel{
		url: public.url, InternalURL: strings.Replace(public.url, "localhost", "127.0.0.1", 1),
		userID: public.userID, signer: public.signer, client: public.client, Instance: "test",
	}
	project, err := internal.EnsureProject(context.Background(), "ClockWise")
	if err != nil || project != z.project {
		t.Fatalf("project = %q, %v, want %q", project, err, z.project)
	}
}
