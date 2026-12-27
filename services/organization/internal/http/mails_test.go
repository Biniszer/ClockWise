package http

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/mail"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

func (e env) mails() []mail.Message {
	e.t.Helper()
	var out []mail.Message
	if err := e.access.SendMails(context.Background(), func(_ context.Context, m mail.Message) error {
		out = append(out, m)
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	slices.SortFunc(out, func(a, b mail.Message) int { return strings.Compare(a.To, b.To) })
	return out
}

func (e env) expectMails(what string, to ...string) {
	e.t.Helper()
	var got []string
	for _, m := range e.mails() {
		if !strings.Contains(m.Subject+m.Body, what) {
			e.t.Fatalf("mail without %q: %s\n%s", what, m.Subject, m.Body)
		}
		got = append(got, m.To)
	}
	if !slices.Equal(got, to) {
		e.t.Fatalf("%s: mails to %v, want %v", what, got, to)
	}
}

func (e env) setEmail(person uuid.UUID, email string) response {
	e.t.Helper()
	body := map[string]any{}
	if email != "" {
		body["email"] = email
	}
	return e.call("PUT", "/v1/persons/"+person.String()+"/account/email", body)
}

func TestN01MailsGoToAdministratorsAndThePersonConcerned(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.activate(testAdmin)
	_, _, production := e.tree()
	anna := e.person("Anna", nil)
	emp := e.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	c := e.challenge("PUT", "/v1/persons/"+anna.Id.String()+"/account/email", map[string]any{"email": "anna@example.com"})
	e.expectMails("nic przed potwierdzeniem")
	e.confirm(c, e.freshLogin(c)).expect(t, http.StatusOK)
	e.expectMails("Zmiana adresu do powiadomień: wykonano", "admin@example.com", "anna@example.com")
	e.setEmail(anna.Id, "anna.nowa@example.com").expect(t, http.StatusOK)
	e.expectMails("Zmiana adresu", "admin@example.com", "anna.nowa@example.com", "anna@example.com")
	e.setEmail(anna.Id, "anna.nowa@example.com").expect(t, http.StatusOK)
	e.expectMails("bez zmian")
	for _, bad := range []string{"anna", "Anna <a@example.com>", "a@example.com\r\nBcc: x@example.com"} {
		e.setEmail(anna.Id, bad).expectProblem(t, http.StatusBadRequest, "validation")
	}

	if _, err := e.pool.Exec(context.Background(), `UPDATE accounts SET state = 'invited' WHERE person_id = $1`, testAdmin); err != nil {
		t.Fatal(err)
	}
	e.setEmail(anna.Id, "anna@example.com").expect(t, http.StatusOK)
	e.expectMails("Zmiana adresu", "admin@example.com", "anna.nowa@example.com", "anna@example.com")
	e.setEmail(anna.Id, "anna.nowa@example.com").expect(t, http.StatusOK)
	e.mails()
	e.activate(testAdmin)

	grant := map[string]any{"employmentId": emp.Id, "roleId": store.AdministratorRole, "scope": organizationScope()}
	second, _, _ := e.administrator("Drugi", production.Id)
	c = e.challenge("POST", "/v1/role-assignments", grant)
	e.confirm(c, e.freshLogin(c)).expect(t, http.StatusAccepted)
	e.expectMails("czeka na drugiego administratora", "admin@example.com", "anna.nowa@example.com", "drugi@example.com")
	second.send("POST", "/v1/access-requests/"+c.Request.Id.String()+"/reject", nil).expect(t, http.StatusOK)
	e.expectMails("Nadanie roli: odrzucono", "admin@example.com", "anna.nowa@example.com", "drugi@example.com")
	c = e.challenge("POST", "/v1/role-assignments", grant)
	e.confirm(c, e.freshLogin(c)).expect(t, http.StatusAccepted)
	e.mails()
	e.advance(store.ApprovalTTL)
	if err := e.access.ExpireRequests(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.expectMails("wygasło", "admin@example.com", "anna.nowa@example.com", "drugi@example.com")

	for _, name := range []string{"Bolek", "Celina"} {
		e.setEmail(e.person(name, nil).Id, strings.ToLower(name)+"@example.com").expect(t, http.StatusOK)
	}
	e.mails()
	page := into[api.PersonPage](t, e.call("GET", "/v1/persons", nil).expect(t, http.StatusOK))
	var accounts []map[string]any
	for _, p := range page.Items {
		if p.LastName == "Bolek" || p.LastName == "Celina" {
			accounts = append(accounts, map[string]any{"personId": p.Id, "login": strings.ToLower(p.LastName)})
		}
	}
	e.call("POST", "/v1/accounts", map[string]any{"accounts": accounts}).expect(t, http.StatusOK)
	e.expectMails("liczba osób: 2", "admin@example.com", "bolek@example.com", "celina@example.com", "drugi@example.com")
}

func TestN02AdministratorKeepsAnAddress(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	anna := e.person("Anna", nil)
	emp := e.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	grant := map[string]any{"employmentId": emp.Id, "roleId": store.AdministratorRole, "scope": organizationScope()}
	e.send("POST", "/v1/role-assignments", grant).expectProblem(t, http.StatusUnprocessableEntity, "administrator_email_missing")
	e.setEmail(anna.Id, "anna@example.com").expect(t, http.StatusOK)
	e.call("POST", "/v1/role-assignments", grant).expect(t, http.StatusCreated)
	e.setEmail(anna.Id, "").expectProblem(t, http.StatusUnprocessableEntity, "administrator_email_missing")

	hr := e.person("Kadrowa", nil)
	e.grant(e.employment(hr.Id, production.Id, "2026-01-01", nil, full()).Id, hrRole, organizationScope())
	kadry := e.login(hr.Id)
	kadry.setEmail(anna.Id, "obcy@example.com").expectProblem(t, http.StatusForbidden, "escalation")
	kadry.call("GET", "/v1/access-requests/mail", nil).expectProblem(t, http.StatusForbidden, "forbidden")
	if _, err := e.pools[migrations.APIRole].Exec(context.Background(), `UPDATE accounts SET email = 'x@example.com'`); err == nil {
		t.Fatal("organization changed an address")
	}
	if _, err := e.pools[migrations.APIRole].Exec(context.Background(), `SELECT * FROM access_mails`); err == nil {
		t.Fatal("organization reads the mails")
	}
}

func TestN03OutageDelaysMailsAndRefusalIsReported(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.activate(testAdmin)
	anna := e.person("Anna", nil)
	ctx := context.Background()
	tried := 0
	fails := func(err error) {
		t.Helper()
		if err := e.access.SendMails(ctx, func(context.Context, mail.Message) error { tried++; return err }); err != nil {
			t.Fatal(err)
		}
	}
	status := func() api.MailStatus {
		t.Helper()
		return into[api.MailStatus](t, e.call("GET", "/v1/access-requests/mail", nil).expect(t, http.StatusOK))
	}
	e.setEmail(anna.Id, "anna@example.com").expect(t, http.StatusOK)
	fails(errors.New("connection refused"))
	fails(errors.New("connection refused"))
	if tried != 2 {
		t.Fatalf("%d attempts, want one per round", tried)
	}
	if s := status(); s.AdministratorsWithoutEmail != 0 || !s.Enabled || s.Waiting != 2 || s.LastError == nil || len(s.Failed) != 0 {
		t.Fatalf("status = %+v", s)
	}
	e.expectMails("za wcześnie")
	e.advance(time.Minute)
	e.expectMails("Zmiana adresu", "admin@example.com", "anna@example.com")

	e.setEmail(anna.Id, "").expect(t, http.StatusOK)
	fails(&mail.RefusedError{Err: errors.New("550 no such user")})
	if s := status(); s.Waiting != 0 || len(s.Failed) != 2 || !strings.Contains(s.Failed[0].Error, "550") {
		t.Fatalf("status = %+v", s)
	}
	audit := into[api.AuditPage](t, e.call("GET", "/v1/assignment-audit?limit=1", nil).expect(t, http.StatusOK)).Items[0]
	if audit.Kind != api.AuditEntryKindMail || (*audit.After)["outcome"] != "failed" {
		t.Fatalf("audit = %+v", audit)
	}
	e.advance(31 * 24 * time.Hour)
	e.expectMails("stare porażki znikają")
	if s := status(); len(s.Failed) != 0 {
		t.Fatalf("status = %+v", s)
	}

	settings := func() int {
		return e.count(`SELECT count(*) FROM assignment_audit WHERE kind = 'mail' AND after ? 'enabled'`)
	}
	for i, enabled := range []bool{true, false, false, true} {
		if err := e.access.WithMail(enabled, "test").RecordMailSetting(ctx); err != nil {
			t.Fatal(err)
		}
		if want := []int{0, 1, 1, 2}[i]; settings() != want {
			t.Fatalf("step %d: %d entries, want %d", i, settings(), want)
		}
	}
}

func TestN04ServerCodeOfAnAdministratorLivesOneHour(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.tree()
	if _, err := e.pool.Exec(ctx, `DELETE FROM role_assignments`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.access.Bootstrap(ctx, store.BootstrapInput{Login: "szefowa", FirstName: "Ewa", LastName: "Szefowa"}); !errors.Is(err, organization.ErrAdministratorEmail) {
		t.Fatalf("bootstrap without an address = %v", err)
	}
	p, err := e.access.Bootstrap(ctx, store.BootstrapInput{Login: "szefowa", FirstName: "Ewa", LastName: "Szefowa", Email: "ewa@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	e.expectMails("Utworzenie pierwszego administratora: wykonano", "ewa@example.com")
	provider := &fakeProvider{}
	revoke := func(want int) {
		t.Helper()
		if err := e.access.RevokeExpiredCodes(ctx, provider); err != nil {
			t.Fatal(err)
		}
		if provider.codes != want {
			t.Fatalf("%d codes generated, want %d", provider.codes, want)
		}
	}
	code := func() {
		t.Helper()
		if c, err := e.access.ServerCode(ctx, p.ID, provider); err != nil || c.Code == "" {
			t.Fatalf("code = %+v, %v", c, err)
		}
	}
	code()
	e.advance(59 * time.Minute)
	revoke(1)
	e.advance(time.Minute)
	revoke(2)
	revoke(2)

	code()
	if _, err := e.access.ActivationCode(ctx, p.ID, provider); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	revoke(4)

	code()
	provider.methods = map[string][]string{"zitadel-szefowa": {"AUTHENTICATION_METHOD_TYPE_PASSWORD", "AUTHENTICATION_METHOD_TYPE_TOTP"}}
	e.advance(time.Hour)
	revoke(5)

	if _, err := e.pool.Exec(ctx, `UPDATE accounts SET state = 'blocked' WHERE person_id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.access.RecoverLogin(ctx, "nikt"); !errors.Is(err, organization.ErrNotFound) {
		t.Fatalf("unknown login = %v", err)
	}
	if got, err := e.access.RecoverLogin(ctx, "szefowa"); err != nil || got.Account != organization.AccountPending {
		t.Fatalf("recovery = %+v, %v", got, err)
	}
	e.expectMails("Odzyskanie dostępu administratora: wykonano", "ewa@example.com")
	provider.methods = nil
	code()
	if len(provider.deleted) != 1 {
		t.Fatalf("deleted accounts = %v", provider.deleted)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM role_assignments`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.access.RecoverLogin(ctx, "szefowa"); !errors.Is(err, organization.ErrNotAdministrator) {
		t.Fatalf("recovery without the role = %v", err)
	}
}
