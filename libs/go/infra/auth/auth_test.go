package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
)

const (
	issuer   = "http://idp.test"
	audience = "clockwise"
)

type idp struct {
	t       *testing.T
	mu      sync.Mutex
	keys    map[string]*rsa.PrivateKey
	public  []string
	fetches atomic.Int64
	server  *httptest.Server
}

func newProvider(t *testing.T) *idp {
	t.Helper()
	p := &idp{t: t, keys: map[string]*rsa.PrivateKey{}}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p.fetches.Add(1)
		p.mu.Lock()
		defer p.mu.Unlock()
		var set jose.JSONWebKeySet
		for _, kid := range p.public {
			set.Keys = append(set.Keys, jose.JSONWebKey{Key: &p.keys[kid].PublicKey, KeyID: kid, Algorithm: string(jose.RS256), Use: "sig"})
		}
		_ = json.NewEncoder(w).Encode(set)
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *idp) key(kid string, published bool) {
	p.t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		p.t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys[kid] = k
	if published {
		p.public = append(p.public, kid)
	}
}

func (p *idp) token(kid string, claims jwt.Claims) string {
	p.t.Helper()
	p.mu.Lock()
	key := p.keys[kid]
	p.mu.Unlock()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", kid))
	if err != nil {
		p.t.Fatal(err)
	}
	raw, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		p.t.Fatal(err)
	}
	return raw
}

func valid(sub string) jwt.Claims {
	now := time.Now()
	return jwt.Claims{
		Issuer: issuer, Subject: sub, Audience: jwt.Audience{audience, "other"},
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Hour)),
	}
}

var known = uuid.New()

func resolver(_ context.Context, sub string) (uuid.UUID, bool, error) {
	if sub == "blocked" {
		return known, true, ErrBlocked
	}
	return known, sub == "known", nil
}

func serve(t *testing.T, a *Authenticator) func(token string) (int, string) {
	t.Helper()
	srv := httptest.NewServer(a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := Person(r.Context()); !ok || id != known {
			w.WriteHeader(http.StatusTeapot)
		}
	})))
	t.Cleanup(srv.Close)
	return func(token string) (int, string) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var body struct{ Code string }
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body.Code
	}
}

func TestTokensAreVerifiedAndMappedToPersons(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.key("k1", true)
	p.key("forged", false)
	call := serve(t, New(issuer, audience, &KeySet{URL: p.server.URL}, resolver))

	if status, _ := call(p.token("k1", valid("known"))); status != http.StatusOK {
		t.Fatalf("valid token = %d", status)
	}
	expired := valid("known")
	expired.Expiry = jwt.NewNumericDate(time.Now().Add(-time.Hour))
	wrongAudience := valid("known")
	wrongAudience.Audience = jwt.Audience{"someone-else"}
	wrongIssuer := valid("known")
	wrongIssuer.Issuer = "http://evil.test"
	for name, token := range map[string]string{
		"missing":        "",
		"garbage":        "not-a-jwt",
		"forged":         p.token("forged", valid("known")),
		"expired":        p.token("k1", expired),
		"wrong audience": p.token("k1", wrongAudience),
		"wrong issuer":   p.token("k1", wrongIssuer),
	} {
		if status, code := call(token); status != http.StatusUnauthorized || code != "unauthenticated" {
			t.Errorf("%s token = %d %q", name, status, code)
		}
	}
	if status, code := call(p.token("k1", valid("stranger"))); status != http.StatusForbidden || code != "unknown_identity" {
		t.Fatalf("unknown subject = %d %q", status, code)
	}
	if status, code := call(p.token("k1", valid("blocked"))); status != http.StatusForbidden || code != "account_blocked" {
		t.Fatalf("blocked subject = %d %q", status, code)
	}
}

func TestRotatedKeysAreFetchedAtMostOncePerMinute(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.key("k1", true)
	now := time.Now()
	keys := &KeySet{URL: p.server.URL, now: func() time.Time { return now }}
	call := serve(t, New(issuer, audience, keys, resolver))

	if status, _ := call(p.token("k1", valid("known"))); status != http.StatusOK || p.fetches.Load() != 1 {
		t.Fatalf("first call = %d after %d fetches", status, p.fetches.Load())
	}
	p.key("k2", true)
	if status, _ := call(p.token("k2", valid("known"))); status != http.StatusUnauthorized || p.fetches.Load() != 1 {
		t.Fatalf("rotated key within a minute = %d after %d fetches", status, p.fetches.Load())
	}
	now = now.Add(refreshInterval)
	if status, _ := call(p.token("k2", valid("known"))); status != http.StatusOK || p.fetches.Load() != 2 {
		t.Fatalf("rotated key after a minute = %d after %d fetches", status, p.fetches.Load())
	}
	p.key("k3", false)
	for range 3 {
		call(p.token("k3", valid("known")))
	}
	if p.fetches.Load() != 2 {
		t.Fatalf("unknown keys caused %d fetches", p.fetches.Load())
	}
}

func TestAbandonedRequestDoesNotLoseTheKeys(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.key("k1", true)
	keys := &KeySet{URL: p.server.URL}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := keys.VerifySignature(gone, p.token("k1", valid("known"))); err != nil {
		t.Fatalf("caller gone before the keys arrived = %v", err)
	}
	if _, err := keys.VerifySignature(context.Background(), p.token("k1", valid("known"))); err != nil || p.fetches.Load() != 1 {
		t.Fatalf("next caller = %v after %d fetches", err, p.fetches.Load())
	}
}

func TestFailedFetchIsRetriedAfterASecond(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.key("k1", true)
	now := time.Now()
	keys := &KeySet{URL: "http://127.0.0.1:1", now: func() time.Time { return now }}
	token := p.token("k1", valid("known"))
	verify := func() error {
		_, err := keys.VerifySignature(context.Background(), token)
		return err
	}
	if verify() == nil {
		t.Fatal("verified without keys")
	}
	keys.URL = p.server.URL
	if verify() == nil || p.fetches.Load() != 0 {
		t.Fatalf("retried at once, %d fetches", p.fetches.Load())
	}
	now = now.Add(retryInterval)
	if err := verify(); err != nil {
		t.Fatalf("retry after %s = %v", retryInterval, err)
	}
}
