package idp

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"slices"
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
	Instance    string
	InternalURL string

	url    string
	userID string
	signer jose.Signer
	client *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
	org     string
	tenant  string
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
	now := time.Now().Round(0)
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

type NewUser struct {
	Login     string
	FirstName string
	LastName  string
	Email     *string
}

type ActivationCode struct {
	Code      string
	URL       string
	ExpiresAt time.Time
}

func (z *Zitadel) technicalEmail(login string) string {
	return login + "@users." + z.Instance + ".invalid"
}

func (z *Zitadel) CreateUser(ctx context.Context, u NewUser) (string, error) {
	email := map[string]any{"email": z.technicalEmail(u.Login), "isVerified": true}
	if u.Email != nil {
		email = map[string]any{"email": *u.Email, "sendCode": map[string]any{}}
	}
	var out struct {
		UserID string `json:"userId"`
	}
	if err := z.call(ctx, http.MethodPost, "/v2/users/human", map[string]any{
		"username": u.Login,
		"profile":  map[string]string{"givenName": u.FirstName, "familyName": u.LastName},
		"email":    email,
	}, &out); err != nil {
		return "", fmt.Errorf("create user: %w", err)
	}
	if out.UserID == "" {
		return "", errors.New("create user: empty userId")
	}
	return out.UserID, nil
}

func (z *Zitadel) do(ctx context.Context, method, path, contentType string, body io.Reader, token string, out any) error {
	base := z.url
	if z.InternalURL != "" {
		base = strings.TrimRight(z.InternalURL, "/")
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return err
	}
	if z.InternalURL != "" {
		public, err := url.Parse(z.url)
		if err != nil {
			return fmt.Errorf("identity provider url: %w", err)
		}
		req.Host = public.Hostname()
		req.Header.Set("X-Zitadel-Public-Host", public.Host)
	}
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		z.mu.Lock()
		tenant := z.tenant
		z.mu.Unlock()
		if tenant != "" {
			req.Header.Set("x-zitadel-orgid", tenant)
		}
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
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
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

func (z *Zitadel) RemoveOtherMachineKeys(ctx context.Context, userID, keepKeyID string) error {
	var out struct {
		Result []struct {
			ID     string `json:"id"`
			UserID string `json:"userId"`
		} `json:"result"`
	}
	if err := z.call(ctx, http.MethodPost, "/v2/users/keys/search", map[string]any{
		"filters": []any{map[string]any{"userIdFilter": map[string]string{"id": userID}}},
	}, &out); err != nil {
		return fmt.Errorf("list machine keys: %w", err)
	}
	for _, k := range out.Result {
		if k.UserID != userID || k.ID == keepKeyID {
			continue
		}
		if err := z.removeMachineKey(ctx, userID, k.ID); err != nil {
			return err
		}
	}
	return nil
}

func (z *Zitadel) removeMachineKey(ctx context.Context, userID, keyID string) error {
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

const inviteGenerator = "/admin/v1/secretgenerators/SECRET_GENERATOR_TYPE_INVITE_CODE"

func (z *Zitadel) EnsureInviteTTL(ctx context.Context, ttl time.Duration) error {
	var current struct {
		SecretGenerator map[string]any `json:"secretGenerator"`
	}
	if err := z.call(ctx, http.MethodGet, inviteGenerator, nil, &current); err != nil {
		return fmt.Errorf("invite code generator: %w", err)
	}
	g := current.SecretGenerator
	if expiry, err := time.ParseDuration(fmt.Sprint(g["expiry"])); err != nil || expiry != ttl {
		delete(g, "details")
		delete(g, "generatorType")
		g["expiry"] = fmt.Sprintf("%ds", int64(ttl.Seconds()))
		if err := z.call(ctx, http.MethodPut, inviteGenerator, g, nil); err != nil && !notChanged(err) {
			return fmt.Errorf("invite code expiry: %w", err)
		}
	}
	return nil
}

func notChanged(err error) bool {
	var refused *PermanentError
	if !errors.As(err, &refused) {
		return false
	}
	m := strings.ToLower(refused.Message)
	return strings.Contains(m, "notchanged") || strings.Contains(m, "no changes") || strings.Contains(m, "not been changed")
}

func (z *Zitadel) ActivationCode(ctx context.Context, userID string, ttl time.Duration) (ActivationCode, error) {
	org, err := z.organization(ctx)
	if err != nil {
		return ActivationCode{}, err
	}
	var out struct {
		InviteCode string `json:"inviteCode"`
	}
	if err := z.call(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(userID)+"/invite_code", map[string]any{"returnCode": map[string]any{}}, &out); err != nil {
		return ActivationCode{}, fmt.Errorf("activation code: %w", err)
	}
	if out.InviteCode == "" {
		return ActivationCode{}, errors.New("activation code: empty inviteCode")
	}
	link := url.Values{"userId": {userID}, "code": {out.InviteCode}, "organization": {org}, "invite": {"true"}}
	return ActivationCode{
		Code:      out.InviteCode,
		URL:       z.url + "/ui/v2/login/verify?" + link.Encode(),
		ExpiresAt: time.Now().Add(ttl),
	}, nil
}

type loginPolicy map[string]any

func (z *Zitadel) EnsureLoginPolicy(ctx context.Context) error {
	var current struct {
		Policy    loginPolicy `json:"policy"`
		IsDefault bool        `json:"isDefault"`
	}
	if err := z.call(ctx, http.MethodGet, "/management/v1/policies/login", nil, &current); err != nil {
		return fmt.Errorf("login policy: %w", err)
	}
	p := current.Policy
	for _, k := range []string{"details", "isDefault", "idps"} {
		delete(p, k)
	}
	p["allowUsernamePassword"] = true
	p["allowRegister"] = false
	p["allowExternalIdp"] = false
	p["forceMfa"] = true
	p["forceMfaLocalOnly"] = false
	p["passwordlessType"] = "PASSWORDLESS_TYPE_ALLOWED"
	second := []string{"SECOND_FACTOR_TYPE_OTP", "SECOND_FACTOR_TYPE_U2F"}
	multi := []string{"MULTI_FACTOR_TYPE_U2F_WITH_VERIFICATION"}
	if current.IsDefault {
		p["secondFactors"], p["multiFactors"] = second, multi
		if err := z.call(ctx, http.MethodPost, "/management/v1/policies/login", p, nil); err != nil {
			return fmt.Errorf("add login policy: %w", err)
		}
		return nil
	}
	has := func(key, value string) bool {
		list, _ := p[key].([]any)
		for _, v := range list {
			if v == value {
				return true
			}
		}
		return false
	}
	delete(p, "secondFactors")
	delete(p, "multiFactors")
	if err := z.call(ctx, http.MethodPut, "/management/v1/policies/login", p, nil); err != nil && !notChanged(err) {
		return fmt.Errorf("update login policy: %w", err)
	}
	for _, f := range second {
		if !has("secondFactors", f) {
			if err := z.call(ctx, http.MethodPost, "/management/v1/policies/login/second_factors", map[string]string{"type": f}, nil); err != nil && !alreadyExists(err) {
				return fmt.Errorf("second factor %s: %w", f, err)
			}
		}
	}
	for _, f := range multi {
		if !has("multiFactors", f) {
			if err := z.call(ctx, http.MethodPost, "/management/v1/policies/login/multi_factors", map[string]string{"type": f}, nil); err != nil && !alreadyExists(err) {
				return fmt.Errorf("multi factor %s: %w", f, err)
			}
		}
	}
	return nil
}

func alreadyExists(err error) bool {
	var refused *PermanentError
	return errors.As(err, &refused) && (refused.Status == http.StatusConflict || strings.Contains(refused.Message, "AlreadyExist"))
}

func (z *Zitadel) EnsureWebClient(ctx context.Context, projectID, name string, origins []string) (string, error) {
	redirects := make([]string, 0, len(origins))
	logouts := make([]string, 0, len(origins))
	dev := false
	for _, o := range origins {
		o = strings.TrimRight(o, "/")
		redirects = append(redirects, o+"/callback", o+"/confirm")
		logouts = append(logouts, o+"/")
		dev = dev || strings.HasPrefix(o, "http://")
	}
	config := map[string]any{ //nolint:gosec
		"redirectUris":           redirects,
		"postLogoutRedirectUris": logouts,
		"responseTypes":          []string{"OIDC_RESPONSE_TYPE_CODE"},
		"grantTypes":             []string{"OIDC_GRANT_TYPE_AUTHORIZATION_CODE", "OIDC_GRANT_TYPE_REFRESH_TOKEN"},
		"appType":                "OIDC_APP_TYPE_USER_AGENT",
		"authMethodType":         "OIDC_AUTH_METHOD_TYPE_NONE",
		"accessTokenType":        "OIDC_TOKEN_TYPE_JWT",
		"devMode":                dev,
	}
	base := "/management/v1/projects/" + url.PathEscape(projectID) + "/apps"
	var found struct {
		Result []struct {
			ID         string `json:"id"`
			OIDCConfig struct {
				ClientID string `json:"clientId"`
			} `json:"oidcConfig"`
		} `json:"result"`
	}
	if err := z.call(ctx, http.MethodPost, base+"/_search", map[string]any{"queries": []any{map[string]any{
		"nameQuery": map[string]string{"name": name, "method": "TEXT_QUERY_METHOD_EQUALS"},
	}}}, &found); err != nil {
		return "", fmt.Errorf("search web client: %w", err)
	}
	if len(found.Result) > 0 {
		app := found.Result[0]
		if err := z.call(ctx, http.MethodPut, base+"/"+url.PathEscape(app.ID)+"/oidc_config", config, nil); err != nil && !notChanged(err) {
			return "", fmt.Errorf("update web client: %w", err)
		}
		return app.OIDCConfig.ClientID, nil
	}
	config["name"] = name
	var created struct {
		ClientID string `json:"clientId"`
	}
	if err := z.call(ctx, http.MethodPost, base+"/oidc", config, &created); err != nil {
		return "", fmt.Errorf("create web client: %w", err)
	}
	return created.ClientID, nil
}

func (z *Zitadel) EnsureLockoutPolicy(ctx context.Context, passwordAttempts, otpAttempts int) error {
	var current struct {
		IsDefault bool `json:"isDefault"`
	}
	if err := z.call(ctx, http.MethodGet, "/management/v1/policies/lockout", nil, &current); err != nil {
		return fmt.Errorf("lockout policy: %w", err)
	}
	method := http.MethodPut
	if current.IsDefault {
		method = http.MethodPost
	}
	policy := map[string]int{"maxPasswordAttempts": passwordAttempts, "maxOtpAttempts": otpAttempts}
	if err := z.call(ctx, method, "/management/v1/policies/lockout", policy, nil); err != nil && !notChanged(err) {
		return fmt.Errorf("set lockout policy: %w", err)
	}
	return nil
}

//go:embed branding/*.svg
var branding embed.FS

var brandColors = map[string]string{
	"primaryColor":     "#1F8A5B",
	"primaryColorDark": "#4CC38A",
	"fontColor":        "#15171C",
	"fontColorDark":    "#F5F5F2",
}

var brandAssets = map[string]string{
	"/assets/v1/org/policy/label/logo":      "branding/logo-jasne.svg",
	"/assets/v1/org/policy/label/logo/dark": "branding/logo-ciemne.svg",
	"/assets/v1/org/policy/label/icon":      "branding/znak-jasny.svg",
	"/assets/v1/org/policy/label/icon/dark": "branding/znak-ciemny.svg",
}

func (z *Zitadel) EnsureBranding(ctx context.Context) error {
	var current struct {
		Policy    map[string]any `json:"policy"`
		IsDefault bool           `json:"isDefault"`
	}
	if err := z.call(ctx, http.MethodGet, "/management/v1/policies/label", nil, &current); err != nil {
		return fmt.Errorf("label policy: %w", err)
	}
	policy := map[string]any{"themeMode": "THEME_MODE_AUTO"}
	for _, k := range []string{"backgroundColor", "backgroundColorDark", "warnColor", "warnColorDark", "hideLoginNameSuffix", "disableWatermark"} {
		if v, ok := current.Policy[k]; ok {
			policy[k] = v
		}
	}
	for k, v := range brandColors {
		policy[k] = v
	}
	method := http.MethodPut
	if current.IsDefault {
		method = http.MethodPost
	}
	if err := z.call(ctx, method, "/management/v1/policies/label", policy, nil); err != nil && !notChanged(err) {
		return fmt.Errorf("set label policy: %w", err)
	}
	for path, file := range brandAssets {
		if err := z.upload(ctx, path, file); err != nil {
			return err
		}
	}
	if err := z.call(ctx, http.MethodPost, "/management/v1/policies/label/_activate", map[string]any{}, nil); err != nil && !notChanged(err) {
		return fmt.Errorf("activate label policy: %w", err)
	}
	return nil
}

func (z *Zitadel) upload(ctx context.Context, path, file string) error {
	content, err := branding.ReadFile(file)
	if err != nil {
		return err
	}
	token, err := z.accessToken(ctx)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreatePart(map[string][]string{
		"Content-Disposition": {fmt.Sprintf(`form-data; name="file"; filename=%q`, strings.TrimPrefix(file, "branding/"))},
		"Content-Type":        {"image/svg+xml"},
	})
	if err != nil {
		return err
	}
	if _, err := part.Write(content); err != nil {
		return err
	}
	if err := form.Close(); err != nil {
		return err
	}
	var ignored map[string]any
	if err := z.do(ctx, http.MethodPost, path, form.FormDataContentType(), &body, token, &ignored); err != nil {
		return fmt.Errorf("upload %s: %w", file, err)
	}
	return nil
}

func (z *Zitadel) PasswordUser(ctx context.Context, u NewUser, password string) (string, error) {
	pw := map[string]any{"password": password, "changeRequired": false}
	err := z.call(ctx, http.MethodPost, "/v2/users/human", map[string]any{
		"userId":   u.Login,
		"username": u.Login,
		"profile":  map[string]string{"givenName": u.FirstName, "familyName": u.LastName},
		"email":    map[string]any{"email": z.technicalEmail(u.Login), "isVerified": true},
		"password": pw,
	}, nil)
	if alreadyExists(err) {
		err = z.call(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(u.Login)+"/password", map[string]any{"newPassword": pw}, nil)
	}
	if err != nil {
		return "", fmt.Errorf("password user: %w", err)
	}
	return u.Login, nil
}

func (z *Zitadel) RegisterTOTP(ctx context.Context, userID string, code func(secret string) string) (string, error) {
	path := "/v2/users/" + url.PathEscape(userID) + "/totp"
	var refused *PermanentError
	if err := z.call(ctx, http.MethodDelete, path, nil, nil); err != nil && !errors.As(err, &refused) {
		return "", fmt.Errorf("remove totp: %w", err)
	}
	var out struct {
		Secret string `json:"secret"`
	}
	if err := z.call(ctx, http.MethodPost, path, map[string]any{}, &out); err != nil {
		return "", fmt.Errorf("register totp: %w", err)
	}
	if err := z.call(ctx, http.MethodPost, path+"/verify", map[string]string{"code": code(out.Secret)}, nil); err != nil {
		return "", fmt.Errorf("verify totp: %w", err)
	}
	return out.Secret, nil
}

type UserState string

const (
	UserActive   UserState = "USER_STATE_ACTIVE"
	UserInactive UserState = "USER_STATE_INACTIVE"
)

func (z *Zitadel) UserState(ctx context.Context, userID string) (UserState, error) {
	var out struct {
		User struct {
			State UserState `json:"state"`
		} `json:"user"`
	}
	if err := z.call(ctx, http.MethodGet, "/v2/users/"+url.PathEscape(userID), nil, &out); err != nil {
		return "", fmt.Errorf("user state: %w", err)
	}
	return out.User.State, nil
}

func (z *Zitadel) AuthMethods(ctx context.Context, userID string) ([]string, error) {
	var out struct {
		AuthMethodTypes []string `json:"authMethodTypes"`
	}
	if err := z.call(ctx, http.MethodGet, "/v2/users/"+url.PathEscape(userID)+"/authentication_methods", nil, &out); err != nil {
		return nil, fmt.Errorf("authentication methods: %w", err)
	}
	return out.AuthMethodTypes, nil
}

type Factor struct {
	VerifiedAt   time.Time `json:"verifiedAt"`
	UserVerified bool      `json:"userVerified"`
}

type Session struct {
	UserID   string
	Password Factor
	Passkey  Factor
	Second   []Factor
}

func (s Session) StrongSince(t time.Time) bool {
	fresh := func(f Factor) bool { return !f.VerifiedAt.IsZero() && !f.VerifiedAt.Before(t) }
	return fresh(s.Passkey) && s.Passkey.UserVerified || fresh(s.Password) && slices.ContainsFunc(s.Second, fresh)
}

func (z *Zitadel) Session(ctx context.Context, id string) (Session, error) {
	var out struct {
		Session struct {
			Factors struct {
				User struct {
					ID string `json:"id"`
				} `json:"user"`
				Password Factor `json:"password"`
				WebAuthN Factor `json:"webAuthN"`
				TOTP     Factor `json:"totp"`
			} `json:"factors"`
		} `json:"session"`
	}
	if err := z.call(ctx, http.MethodGet, "/v2/sessions/"+url.PathEscape(id), nil, &out); err != nil {
		return Session{}, fmt.Errorf("session: %w", err)
	}
	f := out.Session.Factors
	return Session{UserID: f.User.ID, Password: f.Password, Passkey: f.WebAuthN, Second: []Factor{f.TOTP, f.WebAuthN}}, nil
}

func Activated(methods []string) bool {
	has := func(m string) bool { return slices.Contains(methods, "AUTHENTICATION_METHOD_TYPE_"+m) }
	return has("PASSKEY") || has("PASSWORD") && (has("TOTP") || has("U2F"))
}

func (z *Zitadel) ReactivateUser(ctx context.Context, userID string) error {
	if err := z.call(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(userID)+"/reactivate", map[string]any{}, nil); err != nil {
		return fmt.Errorf("reactivate user: %w", err)
	}
	return nil
}
