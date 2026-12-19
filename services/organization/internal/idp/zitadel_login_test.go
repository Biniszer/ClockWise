package idp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type zitadelUser struct {
	User struct {
		Username string `json:"username"`
		State    string `json:"state"`
		Human    struct {
			Email struct {
				Email      string `json:"email"`
				IsVerified bool   `json:"isVerified"`
			} `json:"email"`
		} `json:"human"`
	} `json:"user"`
}

func (z zitadelEnv) user(t *testing.T, id string) zitadelUser {
	t.Helper()
	var u zitadelUser
	if err := z.adapter.call(context.Background(), http.MethodGet, "/v2/users/"+id, nil, &u); err != nil {
		t.Fatal(err)
	}
	return u
}

func (z zitadelEnv) verifyInvite(id, code string) error {
	return z.adapter.call(context.Background(), http.MethodPost, "/v2/users/"+id+"/invite_code/verify", map[string]string{"verificationCode": code}, nil)
}

func login() string { return "u" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12] }

func TestL01AccountWithEmailUsesTheLoginAsUsername(t *testing.T) {
	z := zitadel(t)
	l, email := login(), "anna@example.com"
	id, err := z.adapter.CreateUser(context.Background(), NewUser{Login: l, FirstName: "Anna", LastName: "Nowak", Email: &email})
	if err != nil {
		t.Fatal(err)
	}
	u := z.user(t, id).User
	if u.Username != l || u.Human.Email.Email != email || u.Human.Email.IsVerified {
		t.Fatalf("user = %+v", u)
	}
}

func TestL02AccountWithoutEmailIsActivatedWithTheCode(t *testing.T) {
	z := zitadel(t)
	ctx := context.Background()
	l := login()
	id, err := z.adapter.CreateUser(ctx, NewUser{Login: l, FirstName: "Jan", LastName: "Bezmaila"})
	if err != nil {
		t.Fatal(err)
	}
	u := z.user(t, id).User
	if u.Username != l || u.Human.Email.Email != l+"@users.test.invalid" || !u.Human.Email.IsVerified {
		t.Fatalf("user = %+v", u)
	}
	before := time.Now()
	code, err := z.adapter.ActivationCode(ctx, id, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(code.URL)
	if err != nil || link.Query().Get("code") != code.Code || link.Query().Get("userId") != id || !strings.HasPrefix(code.URL, z.url+"/ui/v2/login/verify?") {
		t.Fatalf("url = %s, %v", code.URL, err)
	}
	if d := code.ExpiresAt.Sub(before); d < 7*24*time.Hour || d > 7*24*time.Hour+time.Minute {
		t.Fatalf("expires in %v", d)
	}
	var generator struct {
		SecretGenerator struct {
			Expiry string `json:"expiry"`
		} `json:"secretGenerator"`
	}
	if err := z.adapter.call(ctx, http.MethodGet, inviteGenerator, nil, &generator); err != nil || generator.SecretGenerator.Expiry != "604800s" {
		t.Fatalf("invite generator = %+v, %v", generator, err)
	}
	if err := z.verifyInvite(id, code.Code); err != nil {
		t.Fatal(err)
	}
	if err := z.adapter.call(ctx, http.MethodPost, "/v2/users/"+id+"/password", map[string]any{
		"newPassword": map[string]any{"password": "Secr3t-Passw0rd!", "changeRequired": false},
	}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestL03NewCodeInvalidatesThePreviousOne(t *testing.T) {
	z := zitadel(t)
	ctx := context.Background()
	id, err := z.adapter.CreateUser(ctx, NewUser{Login: login(), FirstName: "Ewa", LastName: "Dwakody"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := z.adapter.ActivationCode(ctx, id, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	second, err := z.adapter.ActivationCode(ctx, id, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var refused *PermanentError
	if err := z.verifyInvite(id, first.Code); !errors.As(err, &refused) {
		t.Fatalf("first code after a new one = %v", err)
	}
	if err := z.verifyInvite(id, second.Code); err != nil {
		t.Fatal(err)
	}
}

func TestL07SetupIsIdempotent(t *testing.T) {
	z := zitadel(t)
	ctx := context.Background()
	var clients []string
	both := []string{"http://localhost:4200", "https://clockwise.example"}
	for i, origins := range [][]string{{"http://localhost:4200"}, both, both} {
		project, err := z.adapter.EnsureProject(ctx, "ClockWise")
		if err != nil || project != z.project {
			t.Fatalf("run %d: project %s, %v", i, project, err)
		}
		if err := z.adapter.EnsureLoginPolicy(ctx); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if err := z.adapter.EnsureLockoutPolicy(ctx, 5, 5); err != nil {
			t.Fatalf("run %d: lockout: %v", i, err)
		}
		if err := z.adapter.EnsureBranding(ctx); err != nil {
			t.Fatalf("run %d: branding: %v", i, err)
		}
		client, err := z.adapter.EnsureWebClient(ctx, project, "clockwise-web", origins)
		if err != nil || client == "" {
			t.Fatalf("run %d: client %q, %v", i, client, err)
		}
		clients = append(clients, client)
	}
	if clients[0] != clients[1] || clients[1] != clients[2] {
		t.Fatalf("clients = %v", clients)
	}
	var policy struct {
		Policy struct {
			ForceMfa      bool     `json:"forceMfa"`
			AllowRegister bool     `json:"allowRegister"`
			SecondFactors []string `json:"secondFactors"`
			MultiFactors  []string `json:"multiFactors"`
		} `json:"policy"`
		IsDefault bool `json:"isDefault"`
	}
	if err := z.adapter.call(ctx, http.MethodGet, "/management/v1/policies/login", nil, &policy); err != nil {
		t.Fatal(err)
	}
	p := policy.Policy
	if policy.IsDefault || !p.ForceMfa || p.AllowRegister || !slices.Contains(p.SecondFactors, "SECOND_FACTOR_TYPE_OTP") ||
		!slices.Contains(p.SecondFactors, "SECOND_FACTOR_TYPE_U2F") || !slices.Contains(p.MultiFactors, "MULTI_FACTOR_TYPE_U2F_WITH_VERIFICATION") {
		t.Fatalf("login policy = %+v", policy)
	}
	var apps struct {
		Result []struct {
			OIDCConfig struct {
				ClientID     string   `json:"clientId"`
				RedirectURIs []string `json:"redirectUris"`
				AppType      string   `json:"appType"`
				AuthMethod   string   `json:"authMethodType"`
			} `json:"oidcConfig"`
		} `json:"result"`
	}
	if err := z.adapter.call(ctx, http.MethodPost, "/management/v1/projects/"+z.project+"/apps/_search", map[string]any{}, &apps); err != nil {
		t.Fatal(err)
	}
	if len(apps.Result) != 1 {
		t.Fatalf("apps = %+v", apps)
	}
	c := apps.Result[0].OIDCConfig
	if c.ClientID != clients[0] || !slices.Contains(c.RedirectURIs, "https://clockwise.example/callback") ||
		c.AppType != "OIDC_APP_TYPE_USER_AGENT" || c.AuthMethod != "OIDC_AUTH_METHOD_TYPE_NONE" {
		t.Fatalf("web client = %+v", c)
	}
	var lockout struct {
		Policy struct {
			MaxPasswordAttempts string `json:"maxPasswordAttempts"`
			MaxOtpAttempts      string `json:"maxOtpAttempts"`
		} `json:"policy"`
		IsDefault bool `json:"isDefault"`
	}
	if err := z.adapter.call(ctx, http.MethodGet, "/management/v1/policies/lockout", nil, &lockout); err != nil {
		t.Fatal(err)
	}
	if lockout.IsDefault || lockout.Policy.MaxPasswordAttempts != "5" || lockout.Policy.MaxOtpAttempts != "5" {
		t.Fatalf("lockout policy = %+v", lockout)
	}
}

func TestL07BrandingIsActiveWithLightAndDarkLogos(t *testing.T) {
	z := zitadel(t)
	ctx := context.Background()
	for range 2 {
		if err := z.adapter.EnsureBranding(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var label struct {
		Policy struct {
			PrimaryColor     string `json:"primaryColor"`
			PrimaryColorDark string `json:"primaryColorDark"`
			FontColor        string `json:"fontColor"`
			LogoURL          string `json:"logoUrl"`
			LogoURLDark      string `json:"logoUrlDark"`
			IconURL          string `json:"iconUrl"`
			IconURLDark      string `json:"iconUrlDark"`
			ThemeMode        string `json:"themeMode"`
		} `json:"policy"`
		IsDefault bool `json:"isDefault"`
	}
	if err := z.adapter.call(ctx, http.MethodGet, "/management/v1/policies/label", nil, &label); err != nil {
		t.Fatal(err)
	}
	p := label.Policy
	if label.IsDefault || !strings.EqualFold(p.PrimaryColor, "#1F8A5B") || !strings.EqualFold(p.PrimaryColorDark, "#4CC38A") ||
		!strings.EqualFold(p.FontColor, "#15171C") || p.ThemeMode != "THEME_MODE_AUTO" {
		t.Fatalf("label policy = %+v", label)
	}
	for _, asset := range []string{p.LogoURL, p.LogoURLDark, p.IconURL, p.IconURLDark} {
		if asset == "" {
			t.Fatalf("missing asset in %+v", p)
		}
	}
}

func TestL08StateFollowsActivationDeactivationAndReactivation(t *testing.T) {
	z := zitadel(t)
	ctx := context.Background()
	id, err := z.adapter.CreateUser(ctx, NewUser{Login: login(), FirstName: "Ola", LastName: "Blokowana"})
	if err != nil {
		t.Fatal(err)
	}
	state := func(want UserState) {
		t.Helper()
		if got, err := z.adapter.UserState(ctx, id); err != nil || got != want {
			t.Fatalf("state = %q, %v; want %q", got, err, want)
		}
	}
	state(UserActive) // Zitadel reports a fresh user as active, so activation is read from the methods
	methods := func() []string {
		t.Helper()
		m, err := z.adapter.AuthMethods(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := methods(); len(m) != 0 {
		t.Fatalf("methods before activation = %v", m)
	}
	code, err := z.adapter.ActivationCode(ctx, id, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := z.verifyInvite(id, code.Code); err != nil {
		t.Fatal(err)
	}
	if err := z.adapter.call(ctx, http.MethodPost, "/v2/users/"+id+"/password", map[string]any{
		"newPassword": map[string]any{"password": "Secr3t-Passw0rd!", "changeRequired": false},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// Auth methods are read from an eventually consistent projection, so the password shows up with a delay.
	var m []string
	for range 50 {
		if m = methods(); len(m) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !slices.Equal(m, []string{"AUTHENTICATION_METHOD_TYPE_PASSWORD"}) || Activated(m) {
		t.Fatalf("methods after password = %v", m)
	}
	if err := z.adapter.DeactivateUser(ctx, id); err != nil {
		t.Fatal(err)
	}
	state(UserInactive)
	if err := z.adapter.ReactivateUser(ctx, id); err != nil {
		t.Fatal(err)
	}
	state(UserActive)
}
