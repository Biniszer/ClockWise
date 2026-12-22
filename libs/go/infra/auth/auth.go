package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

const (
	refreshInterval = time.Minute
	retryInterval   = time.Second
)

var algorithms = []jose.SignatureAlgorithm{jose.RS256, jose.ES256}

type KeySet struct {
	URL    string
	Client *http.Client

	mu      sync.Mutex
	keys    jose.JSONWebKeySet
	fetched time.Time
	now     func() time.Time
}

func (k *KeySet) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	token, err := jose.ParseSignedCompact(raw, algorithms)
	if err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}
	if len(token.Signatures) != 1 {
		return nil, errors.New("token must have exactly one signature")
	}
	kid := token.Signatures[0].Header.KeyID
	key, err := k.key(ctx, kid)
	if err != nil {
		return nil, err
	}
	return token.Verify(key)
}

func (k *KeySet) key(ctx context.Context, kid string) (*jose.JSONWebKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if found := k.keys.Key(kid); len(found) > 0 {
		return &found[0], nil
	}
	now := time.Now
	if k.now != nil {
		now = k.now
	}
	if !k.fetched.IsZero() && now().Sub(k.fetched) < refreshInterval {
		return nil, fmt.Errorf("unknown key %q", kid)
	}
	k.fetched = now()
	keys, err := k.fetch(context.WithoutCancel(ctx))
	if err != nil {
		k.fetched = k.fetched.Add(retryInterval - refreshInterval)
		return nil, err
	}
	k.keys = keys
	if found := k.keys.Key(kid); len(found) > 0 {
		return &found[0], nil
	}
	return nil, fmt.Errorf("unknown key %q", kid)
}

func (k *KeySet) fetch(ctx context.Context) (jose.JSONWebKeySet, error) {
	client := k.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.URL, nil)
	if err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("jwks request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("fetch jwks: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return jose.JSONWebKeySet{}, fmt.Errorf("fetch jwks: status %d", resp.StatusCode)
	}
	var keys jose.JSONWebKeySet
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&keys); err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("decode jwks: %w", err)
	}
	return keys, nil
}

var ErrBlocked = errors.New("account blocked")

type Resolver func(ctx context.Context, subject string) (uuid.UUID, bool, error)

type Authenticator struct {
	verifier *oidc.IDTokenVerifier
	resolve  Resolver
}

func New(issuer, audience string, keys *KeySet, resolve Resolver) *Authenticator {
	return &Authenticator{
		verifier: oidc.NewVerifier(issuer, keys, &oidc.Config{
			ClientID:             audience,
			SupportedSigningAlgs: []string{string(jose.RS256), string(jose.ES256)},
		}),
		resolve: resolve,
	}
}

type personKey struct{}

func Person(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(personKey{}).(uuid.UUID)
	return id, ok
}

func WithPerson(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, personKey{}, id)
}

type expiryKey struct{}

func Expiry(ctx context.Context) (time.Time, bool) {
	exp, ok := ctx.Value(expiryKey{}).(time.Time)
	return exp, ok && !exp.IsZero()
}

func WithExpiry(ctx context.Context, exp time.Time) context.Context {
	return context.WithValue(ctx, expiryKey{}, exp)
}

func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || raw == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, r, http.StatusUnauthorized, "unauthenticated")
			return
		}
		token, err := a.verifier.Verify(r.Context(), strings.TrimSpace(raw))
		if err != nil {
			slog.DebugContext(r.Context(), "token rejected", "error", err)
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			problem(w, r, http.StatusUnauthorized, "unauthenticated")
			return
		}
		person, known, err := a.resolve(r.Context(), token.Subject)
		if errors.Is(err, ErrBlocked) {
			problem(w, r, http.StatusForbidden, "account_blocked")
			return
		}
		if err != nil {
			slog.ErrorContext(r.Context(), "resolve identity", "error", err)
			problem(w, r, http.StatusInternalServerError, "internal")
			return
		}
		if !known {
			problem(w, r, http.StatusForbidden, "unknown_identity")
			return
		}
		next.ServeHTTP(w, r.WithContext(WithExpiry(WithPerson(r.Context(), person), token.Expiry)))
	})
}

func problem(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":    "about:blank",
		"title":   http.StatusText(status),
		"status":  status,
		"code":    code,
		"traceId": trace.SpanContextFromContext(r.Context()).TraceID().String(),
	})
}
