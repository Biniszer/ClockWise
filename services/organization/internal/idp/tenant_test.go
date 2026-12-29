package idp

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func refused(t *testing.T, what string, err error) {
	t.Helper()
	var p *PermanentError
	if !errors.As(err, &p) || p.Status != http.StatusForbidden && p.Status != http.StatusNotFound {
		t.Errorf("%s = %v, want refusal", what, err)
	}
}

func restricted(t *testing.T) (owner, service *Zitadel) {
	t.Helper()
	z := zitadel(t)
	ctx := context.Background()
	owner = &Zitadel{url: z.adapter.url, userID: z.adapter.userID, signer: z.adapter.signer, client: z.adapter.client, Instance: "test"}
	const account = "organization-service"
	for range 2 {
		if err := owner.EnsureOrganization(ctx, "ClockWise tenant"); err != nil {
			t.Fatal(err)
		}
		if err := owner.EnsureServiceAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
	}
	if err := owner.EnsureInviteTTL(ctx, 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	raw, err := owner.NewServiceKey(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if service, err = Load(z.url, file); err != nil {
		t.Fatal(err)
	}
	service.Instance = "test"
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err = service.organization(ctx); err == nil {
			return owner, service
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func TestS01RestrictedAccountCoversTheAdapter(t *testing.T) {
	owner, service := restricted(t)
	ctx := context.Background()
	if owner.org != service.org {
		t.Fatalf("service account in organization %s, want %s", service.org, owner.org)
	}
	id, err := service.CreateUser(ctx, NewUser{Login: login(), FirstName: "Anna", LastName: "Nowak"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ActivationCode(ctx, id, 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AuthMethods(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := service.DeactivateUser(ctx, id); err != nil {
		t.Fatal(err)
	}
	if s, err := service.UserState(ctx, id); err != nil || s != UserInactive {
		t.Fatalf("state = %s, %v", s, err)
	}
	if err := service.ReactivateUser(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := service.DeleteUser(ctx, id); err != nil {
		t.Fatal(err)
	}
	device := uuid.Must(uuid.NewV7()).String()
	if err := service.CreateMachineUser(ctx, device, "Kiosk"); err != nil {
		t.Fatal(err)
	}
	var kept string
	for range 2 {
		_, public := kioskKey(t)
		if kept, err = service.AddMachineKey(ctx, device, public); err != nil {
			t.Fatal(err)
		}
		if err := service.RemoveOtherMachineKeys(ctx, device, kept); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var keys struct {
			Result []struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		if err := service.call(ctx, http.MethodPost, "/v2/users/keys/search", map[string]any{
			"filters": []any{map[string]any{"userIdFilter": map[string]string{"id": device}}},
		}, &keys); err != nil {
			t.Fatal(err)
		}
		if len(keys.Result) == 1 && keys.Result[0].ID == kept {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("device keys = %+v, want only %s", keys.Result, kept)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestS02RestrictedAccountCannotEscalate(t *testing.T) {
	owner, service := restricted(t)
	ctx := context.Background()
	project, err := owner.EnsureProject(ctx, "ClockWise")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.EnsureWebClient(ctx, project, "clockwise-web", []string{"https://clockwise.test"}); err != nil {
		t.Fatal(err)
	}
	_, public := kioskKey(t)
	_, err = service.AddMachineKey(ctx, owner.userID, public)
	refused(t, "key for the instance owner", err)
	refused(t, "deactivate the instance owner", service.call(ctx, http.MethodPost, "/v2/users/"+owner.userID+"/deactivate", map[string]any{}, nil))
	refused(t, "login policy", service.EnsureLoginPolicy(ctx))
	refused(t, "lockout policy", service.EnsureLockoutPolicy(ctx, 50, 50))
	refused(t, "invite code lifetime", service.EnsureInviteTTL(ctx, time.Hour))
	_, err = service.EnsureWebClient(ctx, project, "clockwise-web", []string{"https://evil.test"})
	refused(t, "redirect addresses", err)
	refused(t, "instance owner role", service.call(ctx, http.MethodPost, "/admin/v1/members", map[string]any{"userId": service.userID, "roles": []string{"IAM_OWNER"}}, nil))
	refused(t, "organization owner role", service.call(ctx, http.MethodPut, "/management/v1/orgs/me/members/"+service.userID, map[string]any{"roles": []string{"ORG_OWNER"}}, nil))
	refused(t, "new organization", service.call(ctx, http.MethodPost, "/v2/organizations", map[string]string{"name": "Evil"}, nil))
}

func TestS03OnlyTheOwnerRegistersASecondFactorForOthers(t *testing.T) {
	owner, service := restricted(t)
	ctx := context.Background()
	id, err := service.PasswordUser(ctx, NewUser{Login: login(), FirstName: "E2E", LastName: "Web"}, "Secr3t-Passw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.RegisterTOTP(ctx, id, func(string) string { return "000000" })
	refused(t, "second factor for another user", err)
	if _, err := owner.RegisterTOTP(ctx, id, func(string) string { return "000000" }); err == nil || !strings.Contains(err.Error(), "verify totp") {
		t.Fatalf("owner = %v, want refusal only of the wrong code", err)
	}
}

func totp(t *testing.T, secret string, now time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(strings.ToUpper(secret), "="))
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha1.New, key)
	_ = binary.Write(mac, binary.BigEndian, now.Unix()/30)
	sum := mac.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[len(sum)-1]&0xf:])&0x7fffffff%1_000_000)
}

func TestS04RestrictedAccountReadsWhenTheFactorsWereVerified(t *testing.T) {
	owner, service := restricted(t)
	ctx := context.Background()
	const password = "Secr3t-Passw0rd!"
	id, err := service.PasswordUser(ctx, NewUser{Login: login(), FirstName: "E2E", LastName: "Sesja"}, password)
	if err != nil {
		t.Fatal(err)
	}
	registered := time.Now()
	secret, err := owner.RegisterTOTP(ctx, id, func(s string) string { return totp(t, s, registered) })
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var created struct {
		SessionID string `json:"sessionId"`
	}
	if err := owner.call(ctx, http.MethodPost, "/v2/sessions", map[string]any{"checks": map[string]any{
		"user": map[string]string{"userId": id}, "password": map[string]string{"password": password},
	}}, &created); err != nil {
		t.Fatal(err)
	}
	read := func() Session {
		t.Helper()
		s, err := service.Session(ctx, created.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if s.UserID != id {
			t.Fatalf("session of %q, want %q", s.UserID, id)
		}
		return s
	}
	if read().StrongSince(start) {
		t.Fatal("a password alone counts as two factors")
	}
	time.Sleep(time.Until(registered.Truncate(30 * time.Second).Add(31 * time.Second)))
	if err := owner.call(ctx, http.MethodPatch, "/v2/sessions/"+created.SessionID, map[string]any{"checks": map[string]any{
		"totp": map[string]string{"code": totp(t, secret, time.Now())},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	s := read()
	if !s.StrongSince(start) || s.StrongSince(time.Now()) {
		t.Fatalf("session = %+v", s)
	}
	_, err = service.Session(ctx, "none")
	refused(t, "unknown session", err)
}

func TestS05NewActivationCodeRevokesTheFormerOne(t *testing.T) {
	_, service := restricted(t)
	ctx := context.Background()
	id, err := service.CreateUser(ctx, NewUser{Login: login(), FirstName: "E2E", LastName: "Kod"})
	if err != nil {
		t.Fatal(err)
	}
	former, err := service.ActivationCode(ctx, id, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	current, err := service.ActivationCode(ctx, id, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	verify := func(code string) error {
		return service.call(ctx, http.MethodPost, "/v2/users/"+id+"/invite_code/verify", map[string]string{"verificationCode": code}, nil)
	}
	invalid := func(what, code string) {
		t.Helper()
		var e *PermanentError
		if err := verify(code); !errors.As(err, &e) || e.Status != http.StatusBadRequest {
			t.Fatalf("%s = %v, want 400", what, err)
		}
	}
	invalid("former code", former.Code)
	if err := verify(current.Code); err != nil {
		t.Fatalf("current code = %v", err)
	}
	invalid("code used twice", current.Code)
}
