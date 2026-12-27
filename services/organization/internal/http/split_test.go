package http

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

func (e env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e env) finishDeletions() {
	e.t.Helper()
	ctx := context.Background()
	if err := errors.Join(e.access.RevokeDeletedPersons(ctx), e.store.FinishDeletions(ctx)); err != nil {
		e.t.Fatal(err)
	}
}

func TestDatabaseRolesKeepTheProcessesApart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	denied := map[string][]string{
		migrations.APIRole: {
			`INSERT INTO role_assignments SELECT gen_random_uuid(), employment_id, role_id, scope, 1, now(), person_id FROM role_assignments`,
			`UPDATE roles SET permissions = '{}'`,
			`INSERT INTO identities (subject, person_id) SELECT 'thief', person_id FROM accounts`,
			`UPDATE accounts SET state = 'active'`,
			`DELETE FROM assignment_audit`,
			`INSERT INTO idp_jobs (id) VALUES (gen_random_uuid())`,
			`UPDATE devices SET status = 'active'`,
			`SELECT * FROM pairing_codes`,
			`SELECT * FROM access.outbox`,
			`INSERT INTO access.outbox (topic, key, ce_id, ce_type, ce_source) VALUES ('x', '', gen_random_uuid(), '', '')`,
			`DELETE FROM person_deletions`,
			`GRANT organization_access TO organization_api`,
			`SET ROLE organization_access`,
			`CREATE TABLE sneaky (id int)`,
			`ALTER TABLE roles OWNER TO organization_api`,
			`CREATE OR REPLACE VIEW person_accounts AS SELECT 1`,
		},
		migrations.AccessRole: {
			`UPDATE employments SET person_id = person_id`,
			`UPDATE persons SET email = 'x@example.com'`,
			`DELETE FROM persons`,
			`UPDATE badge_keys SET status = 'active'`,
			`SELECT 1 FROM public.outbox FOR UPDATE`,
			`CREATE TABLE access.sneaky (id int)`,
		},
	}
	for role, sql := range map[string]string{
		migrations.APIRole:    `GRANT INSERT ON role_assignments TO organization_api`,
		migrations.AccessRole: `GRANT UPDATE ON persons TO organization_access`,
	} {
		_, _ = e.pools[role].Exec(context.Background(), sql)
	}
	for role, statements := range denied {
		for _, sql := range statements {
			_, err := e.pools[role].Exec(context.Background(), sql)
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != "42501" {
				t.Errorf("%s: %s = %v, want insufficient privilege", role, sql, err)
			}
		}
	}
	for _, topic := range store.AccessTopics {
		_, err := e.pools[migrations.APIRole].Exec(context.Background(),
			`INSERT INTO outbox (topic, key, ce_id, ce_type, ce_source) VALUES ($1, '', gen_random_uuid(), '', '')`, topic)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.ConstraintName != "outbox_topic_check" {
			t.Errorf("public outbox accepted %s: %v", topic, err)
		}
	}
}

func TestEachProcessServesOnlyItsRoutes(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]bool{
		"/v1/roles": true, "/v1/roles/{id}": true, "/v1/role-assignments": true, "/v1/assignment-audit": true, "/v1/devices/{id}/pairing-code": true,
		"/v1/pairings": true, "/v1/accounts": true, "/v1/persons/{id}/account": true, "/v1/persons/{id}/account/block": true,
		"/v1/persons/{id}/activation-code": true, "/v1/persons/{id}": false, "/v1/persons/{id}/badges": false, "/v1/me": false,
		"/v1/imports/persons": false, "/v1/rolesx": false, "/v1/persons/account": false,
	} {
		if AccessPath(path) != want {
			t.Errorf("AccessPath(%s) = %t", path, !want)
		}
	}
	e := newEnv(t)
	for access, handler := range map[bool]http.Handler{
		false: NewRouter(e.pool, e.store, idp.authenticator(e.store)),
		true:  NewAccessRouter(e.pool, e.access, idp.authenticator(e.access), Pairing{}),
	} {
		for _, path := range []string{"/v1/roles", "/v1/me"} {
			r, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, path, http.NoBody)
			w := &status{}
			handler.ServeHTTP(w, r)
			want := http.StatusNotFound
			if AccessPath(path) == access {
				want = http.StatusUnauthorized
			}
			if w.code != want {
				t.Errorf("access=%t %s = %d, want %d", access, path, w.code, want)
			}
		}
	}
}

type status struct {
	strings.Builder
	header http.Header
	code   int
}

func (s *status) Header() http.Header {
	if s.header == nil {
		s.header = http.Header{}
	}
	return s.header
}

func (s *status) WriteHeader(code int) { s.code = code }

func TestAssignmentsOfAMovedEmploymentGrantNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	thief := e.person("Podmiana", nil)
	if _, err := e.pools[migrations.APIRole].Exec(context.Background(), `UPDATE employments SET person_id = $1`, thief.Id); err != nil {
		t.Fatal(err)
	}
	e.login(thief.Id).call("GET", "/v1/role-assignments", nil).expectProblem(t, http.StatusForbidden, "forbidden")
	e.call("GET", "/v1/role-assignments", nil).expectProblem(t, http.StatusForbidden, "forbidden")
}
