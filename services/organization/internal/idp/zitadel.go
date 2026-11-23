package idp

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const scope = "openid urn:zitadel:iam:org:project:id:zitadel:aud"

type PermanentError struct {
	Status  int
	Message string
}

func (e *PermanentError) Error() string {
	return fmt.Sprintf("identity provider refused (%d): %s", e.Status, e.Message)
}

type key struct {
	KeyID  string `json:"keyId"`
	Key    string `json:"key"`
	UserID string `json:"userId"`
}

type Zitadel struct {
	url    string
	userID string
	signer jose.Signer
	client *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
	org     string
}

func Load(baseURL, keyFile string) (*Zitadel, error) {
	raw, err := os.ReadFile(keyFile) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("read identity provider key: %w", err)
	}
	var k key
	if err := json.Unmarshal(raw, &k); err != nil {
		return nil, fmt.Errorf("decode identity provider key: %w", err)
	}
	return New(baseURL, k.UserID, k.KeyID, []byte(k.Key))
}

func New(baseURL, userID, keyID string, pemKey []byte) (*Zitadel, error) {
	block, _ := pem.Decode(pemKey)
	if block == nil {
		return nil, errors.New("identity provider key is not PEM")
	}
	private, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		parsed, err8 := x509.ParsePKCS8PrivateKey(block.Bytes)
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if err8 != nil || !ok {
			return nil, fmt.Errorf("parse identity provider key: %w", err)
		}
		private = rsaKey
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: private}, (&jose.SignerOptions{}).WithHeader("kid", keyID))
	if err != nil {
		return nil, fmt.Errorf("identity provider signer: %w", err)
	}
	return &Zitadel{
		url: strings.TrimRight(baseURL, "/"), userID: userID, signer: signer,
		client: &http.Client{Timeout: 10 * time.Second},
	}, nil
}

func (z *Zitadel) Subject() string { return z.userID }

func (z *Zitadel) accessToken(ctx context.Context) (string, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.token != "" && time.Now().Before(z.expires) {
		return z.token, nil
	}
	token, expires, err := z.grant(ctx, scope)
	if err != nil {
		return "", err
	}
	z.token, z.expires = token, expires
	return token, nil
}

func (z *Zitadel) grant(ctx context.Context, scope string) (string, time.Time, error) {
	now := time.Now()
	assertion, err := jwt.Signed(z.signer).Claims(jwt.Claims{
		Issuer: z.userID, Subject: z.userID, Audience: jwt.Audience{z.url},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Hour)),
	}).Serialize()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign assertion: %w", err)
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
		"scope":      {scope},
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := z.do(ctx, http.MethodPost, "/oauth/v2/token", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), "", &out); err != nil {
		return "", time.Time{}, fmt.Errorf("access token: %w", err)
	}
	return out.AccessToken, now.Add(time.Duration(out.ExpiresIn)*time.Second - time.Minute), nil
}

func (z *Zitadel) CreateUser(ctx context.Context, firstName, lastName, email string) (string, error) {
	token, err := z.accessToken(ctx)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"profile": map[string]string{"givenName": firstName, "familyName": lastName},
		"email":   map[string]any{"email": email, "sendCode": map[string]any{}},
	})
	if err != nil {
		return "", fmt.Errorf("encode user: %w", err)
	}
	var out struct {
		UserID string `json:"userId"`
	}
	if err := z.do(ctx, http.MethodPost, "/v2/users/human", "application/json", bytes.NewReader(body), token, &out); err != nil {
		return "", fmt.Errorf("create user: %w", err)
	}
	if out.UserID == "" {
		return "", errors.New("create user: empty userId")
	}
	return out.UserID, nil
}

func (z *Zitadel) do(ctx context.Context, method, path, contentType string, body io.Reader, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, z.url+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := z.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("status %d: %s", resp.StatusCode, raw)
	case resp.StatusCode >= 400:
		var problem struct{ Message string }
		if json.Unmarshal(raw, &problem) != nil || problem.Message == "" {
			problem.Message = string(raw)
		}
		return &PermanentError{Status: resp.StatusCode, Message: problem.Message}
	}
	return json.Unmarshal(raw, out)
}

func (e *PermanentError) Permanent() bool { return true }

func (z *Zitadel) EnsureProject(ctx context.Context, name string) (string, error) {
	token, err := z.accessToken(ctx)
	if err != nil {
		return "", err
	}
	search, err := json.Marshal(map[string]any{"queries": []any{map[string]any{
		"nameQuery": map[string]string{"name": name, "method": "TEXT_QUERY_METHOD_EQUALS"},
	}}})
	if err != nil {
		return "", err
	}
	var found struct {
		Result []struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := z.do(ctx, http.MethodPost, "/management/v1/projects/_search", "application/json", bytes.NewReader(search), token, &found); err != nil {
		return "", fmt.Errorf("search project: %w", err)
	}
	if len(found.Result) > 0 {
		return found.Result[0].ID, nil
	}
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return "", err
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := z.do(ctx, http.MethodPost, "/management/v1/projects", "application/json", bytes.NewReader(body), token, &created); err != nil {
		return "", fmt.Errorf("create project: %w", err)
	}
	return created.ID, nil
}

func (z *Zitadel) UseJWTAccessTokens(ctx context.Context, name string) error {
	token, err := z.accessToken(ctx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"name": name, "accessTokenType": "ACCESS_TOKEN_TYPE_JWT"})
	if err != nil {
		return err
	}
	var ignored map[string]any
	err = z.do(ctx, http.MethodPut, "/management/v1/users/"+z.userID+"/machine", "application/json", bytes.NewReader(body), token, &ignored)
	var refused *PermanentError
	if errors.As(err, &refused) && strings.Contains(refused.Message, "NotChanged") {
		return nil
	}
	if err != nil {
		return fmt.Errorf("machine user token type: %w", err)
	}
	return nil
}

func (z *Zitadel) TokenFor(ctx context.Context, projectID string) (string, error) {
	token, _, err := z.grant(ctx, "openid urn:zitadel:iam:org:project:id:"+projectID+":aud")
	return token, err
}

func (z *Zitadel) DeleteUser(ctx context.Context, subject string) error {
	token, err := z.accessToken(ctx)
	if err != nil {
		return err
	}
	var ignored map[string]any
	err = z.do(ctx, http.MethodDelete, "/v2/users/"+url.PathEscape(subject), "application/json", nil, token, &ignored)
	var refused *PermanentError
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	return nil
}

func (z *Zitadel) call(ctx context.Context, method, path string, in, out any) error {
	token, err := z.accessToken(ctx)
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode %s: %w", path, err)
		}
		body = bytes.NewReader(raw)
	}
	if out == nil {
		out = &map[string]any{}
	}
	return z.do(ctx, method, path, "application/json", body, token, out)
}

func (z *Zitadel) organization(ctx context.Context) (string, error) {
	z.mu.Lock()
	org := z.org
	z.mu.Unlock()
	if org != "" {
		return org, nil
	}
	var out struct {
		Org struct {
			ID string `json:"id"`
		} `json:"org"`
	}
	if err := z.call(ctx, http.MethodGet, "/management/v1/orgs/me", nil, &out); err != nil {
		return "", fmt.Errorf("own organization: %w", err)
	}
	z.mu.Lock()
	z.org = out.Org.ID
	z.mu.Unlock()
	return out.Org.ID, nil
}

func (z *Zitadel) CreateMachineUser(ctx context.Context, userID, name string) error {
	org, err := z.organization(ctx)
	if err != nil {
		return err
	}
	err = z.call(ctx, http.MethodPost, "/v2/users/new", map[string]any{
		"organizationId": org,
		"userId":         userID,
		"username":       "device-" + userID,
		"machine":        map[string]string{"name": name, "accessTokenType": "ACCESS_TOKEN_TYPE_JWT"},
	}, nil)
	var refused *PermanentError
	if errors.As(err, &refused) && strings.Contains(refused.Message, "AlreadyExisting") {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create machine user: %w", err)
	}
	return nil
}

func (z *Zitadel) AddMachineKey(ctx context.Context, userID string, publicKeyPEM []byte) (string, error) {
	var out struct {
		KeyID string `json:"keyId"`
	}
	if err := z.call(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(userID)+"/keys", map[string]any{"publicKey": publicKeyPEM, "expirationDate": "9999-12-31T23:59:59Z"}, &out); err != nil {
		return "", fmt.Errorf("add machine key: %w", err)
	}
	if out.KeyID == "" {
		return "", errors.New("add machine key: empty keyId")
	}
	return out.KeyID, nil
}

func (z *Zitadel) RemoveMachineKey(ctx context.Context, userID, keyID string) error {
	err := z.call(ctx, http.MethodDelete, "/v2/users/"+url.PathEscape(userID)+"/keys/"+url.PathEscape(keyID), nil, nil)
	var refused *PermanentError
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove machine key: %w", err)
	}
	return nil
}

func (z *Zitadel) DeactivateUser(ctx context.Context, userID string) error {
	err := z.call(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(userID)+"/deactivate", map[string]any{}, nil)
	var refused *PermanentError
	if errors.As(err, &refused) && (refused.Status == http.StatusNotFound || strings.Contains(refused.Message, "already")) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("deactivate user: %w", err)
	}
	return nil
}
