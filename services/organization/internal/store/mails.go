package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/mail"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

const (
	mailLifetime       = 72 * time.Hour
	failedMailLifetime = 30 * 24 * time.Hour

	operationBootstrap = "bootstrap"
	operationRecovery  = "recovery"
)

func (s *Store) WithMail(enabled bool, instance string) *Store {
	s.mail, s.instance = enabled, instance
	return s
}

type notice struct {
	operation string
	status    RequestStatus
	actor     *uuid.UUID
	approver  *uuid.UUID
	subjects  []uuid.UUID
	role      *uuid.UUID
	former    []db.MailRecipientsRow
}

var operationNames = map[string]string{
	"account_request":   "Założenie konta",
	"accounts_request":  "Założenie kont dla wielu osób",
	"account_unblock":   "Odblokowanie konta",
	"account_block":     "Zablokowanie konta administratora",
	"account_email":     "Zmiana adresu do powiadomień",
	"activation_code":   "Wydanie kodu aktywacji",
	"login_reset":       "Reset logowania",
	"assignment_create": "Nadanie roli",
	"assignment_scope":  "Zmiana zakresu roli",
	"assignment_delete": "Odebranie roli administratora",
	"role_update":       "Zmiana uprawnień roli",
	"pairing_code":      "Wydanie kodu parowania urządzenia",
	operationBootstrap:  "Utworzenie pierwszego administratora",
	operationRecovery:   "Odzyskanie dostępu administratora",
}

var statusNames = map[RequestStatus]string{
	RequestAwaitingApproval: "czeka na drugiego administratora",
	RequestDone:             "wykonano",
	RequestRejected:         "odrzucono",
	RequestWithdrawn:        "wycofano",
	RequestExpired:          "wygasło bez zatwierdzenia",
}

func requestNotice(r AccessRequest) notice {
	n := notice{operation: r.Operation, status: r.Status, actor: &r.ActorID, approver: r.ApproverID}
	if r.SubjectID != nil {
		n.subjects = []uuid.UUID{*r.SubjectID}
	}
	for _, raw := range []json.RawMessage{r.After, r.Before} {
		var state struct {
			RoleID *uuid.UUID `json:"roleId"`
		}
		if json.Unmarshal(raw, &state) == nil && state.RoleID != nil {
			n.role = state.RoleID
			break
		}
	}
	return n
}

func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

func personName(ctx context.Context, q *db.Queries, id uuid.UUID) (string, error) {
	p, err := q.GetPerson(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return id.String(), nil
	}
	if err != nil {
		return "", fmt.Errorf("load person: %w", err)
	}
	return oneLine(p.FirstName + " " + p.LastName), nil
}

func (s *Store) compose(ctx context.Context, q *db.Queries, n notice) (subject, body string, err error) {
	var b strings.Builder
	line := func(label, value string) { b.WriteString(label + ": " + value + "\n") }
	line("Operacja", operationNames[n.operation])
	if n.role != nil {
		role, err := q.GetRole(ctx, *n.role)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", "", fmt.Errorf("load role: %w", err)
		}
		if err == nil {
			line("Rola", oneLine(role.Name))
		}
	}
	line("Stan", statusNames[n.status])
	switch len(n.subjects) {
	case 0:
	case 1:
		name, err := personName(ctx, q, n.subjects[0])
		if err != nil {
			return "", "", err
		}
		line("Kogo dotyczy", name)
	default:
		line("Kogo dotyczy", fmt.Sprintf("liczba osób: %d", len(n.subjects)))
	}
	author := "komenda na serwerze"
	if n.actor != nil {
		if author, err = personName(ctx, q, *n.actor); err != nil {
			return "", "", err
		}
	}
	line("Kto zlecił", author)
	if n.approver != nil {
		name, err := personName(ctx, q, *n.approver)
		if err != nil {
			return "", "", err
		}
		line("Kto zdecydował", name)
	}
	zone, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		return "", "", fmt.Errorf("time zone: %w", err)
	}
	line("Kiedy", s.now().In(zone).Format("02.01.2006 15:04 MST"))
	b.WriteString(`
Jeśli nie zlecałeś tej operacji albo się jej nie spodziewasz, od razu skontaktuj się osobiście lub telefonicznie
z administratorem ClockWise i nie używaj otrzymanych kodów. Administrator sprawdzi ekran „Operacje wrażliwe”
i w razie potrzeby zablokuje konto osoby zlecającej.

Ta wiadomość nigdy nie zawiera kodów ani linków do logowania.
`)
	return fmt.Sprintf("[ClockWise %s] %s: %s", s.instance, operationNames[n.operation], statusNames[n.status]), b.String(), nil
}

func (s *Store) notify(ctx context.Context, q *db.Queries, n notice) error {
	if !s.mail {
		return nil
	}
	persons := n.subjects
	if persons == nil {
		persons = []uuid.UUID{}
	}
	recipients, err := q.MailRecipients(ctx, db.MailRecipientsParams{Persons: persons, Permissions: AdministratorPermissions})
	if err != nil {
		return fmt.Errorf("mail recipients: %w", err)
	}
	subject, body, err := s.compose(ctx, q, n)
	if err != nil {
		return err
	}
	for _, to := range append(recipients, n.former...) {
		if err := q.InsertAccessMail(ctx, db.InsertAccessMailParams{
			ID: newID(), PersonID: to.PersonID, Address: to.Email, Subject: subject, Body: body, CreatedAt: s.now().UTC(),
		}); err != nil {
			return fmt.Errorf("queue mail: %w", err)
		}
	}
	return nil
}

func (s *Store) SendMails(ctx context.Context, send func(context.Context, mail.Message) error) error {
	if err := db.New(s.pool).DeleteFailedAccessMails(ctx, s.now().Add(-failedMailLifetime)); err != nil {
		return fmt.Errorf("drop old failed mails: %w", err)
	}
	for {
		more, err := s.sendMail(ctx, send)
		if err != nil || !more {
			return err
		}
	}
}

func (s *Store) sendMail(ctx context.Context, send func(context.Context, mail.Message) error) (bool, error) {
	more := false
	err := s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		m, err := q.ClaimAccessMail(ctx, s.now())
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim mail: %w", err)
		}
		err = send(ctx, mail.Message{ID: m.ID.String(), To: m.Address, Subject: m.Subject, Body: m.Body, Date: m.CreatedAt})
		if err == nil {
			more = true
			return q.DeleteAccessMail(ctx, m.ID)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason, now := err.Error(), s.now().UTC()
		slog.ErrorContext(ctx, "mail not sent", "mail", m.ID, "attempts", m.Attempts+1, "error", err)
		var refused *mail.RefusedError
		if !errors.As(err, &refused) && now.Sub(m.CreatedAt) < mailLifetime {
			return q.RetryAccessMail(ctx, db.RetryAccessMailParams{ID: m.ID, NextAttemptAt: retryAt(m.Attempts, now), LastError: &reason})
		}
		more = true
		if err := q.FailAccessMail(ctx, db.FailAccessMailParams{ID: m.ID, FailedAt: &now, LastError: &reason}); err != nil {
			return fmt.Errorf("fail mail: %w", err)
		}
		return audit(ctx, q, "mail", m.ID, &m.PersonID, nil, map[string]any{"outcome": "failed"})
	})
	return more, err
}

type FailedMail struct {
	PersonID uuid.UUID
	Address  string
	FailedAt time.Time
	Error    string
}

type MailStatus struct {
	Enabled   bool
	Waiting   int64
	LastError string
	Failed    []FailedMail

	AdministratorsWithoutEmail int64
}

func (s *Store) MailStatus(ctx context.Context) (MailStatus, error) {
	out := MailStatus{Enabled: s.mail}
	q := db.New(s.pool)
	delayed, err := q.DelayedAccessMails(ctx)
	if err != nil {
		return out, fmt.Errorf("delayed mails: %w", err)
	}
	out.Waiting, out.LastError = delayed.Waiting, delayed.LastError
	if out.AdministratorsWithoutEmail, err = q.AdministratorsWithoutEmail(ctx, AdministratorPermissions); err != nil {
		return out, fmt.Errorf("administrators without email: %w", err)
	}
	failed, err := q.FailedAccessMails(ctx)
	if err != nil {
		return out, fmt.Errorf("failed mails: %w", err)
	}
	for _, f := range failed {
		out.Failed = append(out.Failed, FailedMail{PersonID: f.PersonID, Address: f.Address, FailedAt: f.FailedAt, Error: f.LastError})
	}
	return out, nil
}

func (s *Store) RecordMailSetting(ctx context.Context) error {
	return s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		last, err := q.LastMailSetting(ctx)
		if err != nil {
			return fmt.Errorf("last mail setting: %w", err)
		}
		if last == s.mail {
			return nil
		}
		return audit(ctx, q, "mail", uuid.Nil, nil, map[string]any{"enabled": last}, map[string]any{"enabled": s.mail})
	})
}

func (s *Store) SetAccountEmail(ctx context.Context, id uuid.UUID, email organization.Opt[string]) (organization.Person, error) {
	var p organization.Person
	err := s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		var err error
		if p, err = lockAccount(ctx, q, id); err != nil {
			return err
		}
		before, former := accountState(p), p.AccountEmail
		changed, err := setAccountEmail(ctx, q, &p, email)
		if err != nil || !changed {
			return err
		}
		if op := sensitive(ctx); op != nil && former.Valid {
			op.former = []db.MailRecipientsRow{{PersonID: id, Email: former.Value}}
		}
		return audit(ctx, q, "account", id, &id, before, accountState(p))
	})
	return p, err
}

func setAccountEmail(ctx context.Context, q *db.Queries, p *organization.Person, email organization.Opt[string]) (bool, error) {
	if email == p.AccountEmail {
		return false, nil
	}
	if email.Valid {
		if err := organization.CheckEmail(email.Value); err != nil {
			return false, err
		}
	}
	p.AccountEmail = email
	if err := q.SetAccountEmail(ctx, db.SetAccountEmailParams{PersonID: p.ID, Email: email.Ptr()}); err != nil {
		return false, fmt.Errorf("set account email: %w", err)
	}
	return true, nil
}
