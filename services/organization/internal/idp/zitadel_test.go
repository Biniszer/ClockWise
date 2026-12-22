package idp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestCreateUserAuthenticatesWithJWTProfile(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var (
		base     string
		created  map[string]any
		tokens   int
		conflict bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/v2/token":
			tokens++
			if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
				http.Error(w, "bad grant", http.StatusBadRequest)
				return
			}
			assertion, err := jwt.ParseSigned(r.PostForm.Get("assertion"), []jose.SignatureAlgorithm{jose.RS256})
			var claims jwt.Claims
			if err != nil || assertion.Claims(&key.PublicKey, &claims) != nil ||
				claims.Subject != "machine" || claims.Issuer != "machine" || !claims.Audience.Contains(base) ||
				assertion.Headers[0].KeyID != "key-1" {
				http.Error(w, "bad assertion", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access", "expires_in": 3600})
		case "/v2/users/human":
			if r.Header.Get("Authorization") != "Bearer access" {
				http.Error(w, "no token", http.StatusUnauthorized)
				return
			}
			if conflict {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "User already exists"})
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&created)
			_ = json.NewEncoder(w).Encode(map[string]string{"userId": "user-1"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	base = srv.URL

	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	z, err := New(srv.URL, "machine", "key-1", pemKey)
	if err != nil {
		t.Fatal(err)
	}
	email := "anna@example.com"
	id, err := z.CreateUser(context.Background(), NewUser{Login: "anna", FirstName: "Anna", LastName: "Nowak", Email: &email})
	if err != nil || id != "user-1" {
		t.Fatalf("create = %q, %v", id, err)
	}
	if profile, _ := created["profile"].(map[string]any); profile["familyName"] != "Nowak" {
		t.Fatalf("created = %v", created)
	}
	conflict = true
	_, err = z.CreateUser(context.Background(), NewUser{Login: "anna", FirstName: "Anna", LastName: "Nowak", Email: &email})
	var permanent *PermanentError
	if !errors.As(err, &permanent) || permanent.Status != http.StatusConflict || permanent.Message != "User already exists" {
		t.Fatalf("conflict = %v", err)
	}
	if tokens != 1 {
		t.Fatalf("%d token requests", tokens)
	}
	if strings.Contains(z.expires.String(), "m=") {
		t.Fatal("token expiry follows the monotonic clock, which stops while the machine is suspended")
	}
}

func TestActivatedNeedsPasswordWithSecondFactorOrPasskey(t *testing.T) {
	t.Parallel()
	m := func(names ...string) []string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = "AUTHENTICATION_METHOD_TYPE_" + n
		}
		return out
	}
	for _, c := range []struct {
		methods []string
		want    bool
	}{
		{nil, false},
		{m("PASSWORD"), false},
		{m("TOTP"), false},
		{m("PASSWORD", "OTP_EMAIL"), false},
		{m("PASSWORD", "TOTP"), true},
		{m("U2F", "PASSWORD"), true},
		{m("PASSKEY"), true},
	} {
		if got := Activated(c.methods); got != c.want {
			t.Errorf("Activated(%v) = %v", c.methods, got)
		}
	}
}
