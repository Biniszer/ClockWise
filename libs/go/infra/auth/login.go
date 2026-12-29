package auth

import (
	"context"
	"fmt"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
)

type Login struct {
	Subject string
	Nonce   string
	Session string
}

type LoginVerifier struct{ verifier *oidc.IDTokenVerifier }

func NewLoginVerifier(issuer, clientID string, keys *KeySet) *LoginVerifier {
	return &LoginVerifier{oidc.NewVerifier(issuer, keys, &oidc.Config{
		ClientID:             clientID,
		SupportedSigningAlgs: []string{string(jose.RS256), string(jose.ES256)},
	})}
}

func (v *LoginVerifier) Verify(ctx context.Context, raw string) (Login, error) {
	token, err := v.verifier.Verify(ctx, raw)
	if err != nil {
		return Login{}, fmt.Errorf("verify id token: %w", err)
	}
	var claims struct {
		Session string `json:"sid"`
	}
	if err := token.Claims(&claims); err != nil {
		return Login{}, fmt.Errorf("decode id token: %w", err)
	}
	return Login{Subject: token.Subject, Nonce: token.Nonce, Session: claims.Session}, nil
}
