package http

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	orgv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

var (
	employeeRole = "019a3a00-0000-7000-8000-000000000001"
	managerRole  = "019a3a00-0000-7000-8000-000000000002"
	hrRole       = "019a3a00-0000-7000-8000-000000000003"
)

func (e env) login(person uuid.UUID) env {
	e.t.Helper()
	subject := "sub-" + person.String()
	if _, err := e.pool.Exec(context.Background(), `WITH a AS (INSERT INTO accounts (person_id) VALUES ($2) ON CONFLICT DO NOTHING) INSERT INTO identities (subject, person_id) VALUES ($1, $2)`, subject, person); err != nil {
		e.t.Fatal(err)
	}
	e.token = idp.token(subject)
	return e
}

func (e env) grant(employment uuid.UUID, role string, scope map[string]any) api.RoleAssignment {
	e.t.Helper()
	body := map[string]any{"employmentId": employment, "roleId": role}
	if scope != nil {
		body["scope"] = scope
	}
	return into[api.RoleAssignment](e.t, e.call("POST", "/v1/role-assignments", body).expect(e.t, http.StatusCreated))
}

func departments(ids ...uuid.UUID) map[string]any {
	var entries []map[string]any
	for _, id := range ids {
		entries = append(entries, map[string]any{"departmentId": id, "includeSubtree": true})
	}
	return map[string]any{"kind": "departments", "departments": entries}
}

func TestA01ManagerSeesOnlyPeopleOfTheDepartment(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	company, _, production := admin.tree()
	warehouse := admin.department("Magazyn", "2025-01-01", &company.Id, nil)
	anna, bolek, boss := admin.person("Anna", nil), admin.person("Bolek", nil), admin.person("Kierownik", nil)
	admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	admin.employment(bolek.Id, warehouse.Id, "2026-01-01", nil, full())
	own := admin.employment(boss.Id, production.Id, "2026-01-01", nil, full())
	admin.grant(own.Id, managerRole, nil)

	manager := admin.login(boss.Id)
	page := into[api.PersonPage](t, manager.call("GET", "/v1/persons", nil).expect(t, http.StatusOK))
	var names []string
	for _, p := range page.Items {
		names = append(names, p.LastName)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Anna", "Kierownik"}) {
		t.Fatalf("visible persons = %v", names)
	}
	manager.call("GET", "/v1/persons/"+bolek.Id.String(), nil).expectProblem(t, http.StatusForbidden, "forbidden")
	manager.call("GET", "/v1/persons/"+anna.Id.String(), nil).expect(t, http.StatusOK)
	manager.call("GET", "/v1/employments?departmentId="+warehouse.Id.String()+"&on=2026-03-01", nil).
		expectProblem(t, http.StatusForbidden, "forbidden")
	manager.call("PUT", "/v1/persons/"+anna.Id.String(), map[string]any{"firstName": "A", "lastName": "B"}, etag(1)).
		expectProblem(t, http.StatusForbidden, "forbidden")
}

func TestA02MovingSomeoneNeedsBothDepartments(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	company, _, production := admin.tree()
	warehouse := admin.department("Magazyn", "2025-01-01", &company.Id, nil)
	anna, kadry := admin.person("Anna", nil), admin.person("Kadry", nil)
	emp := admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	own := admin.employment(kadry.Id, production.Id, "2026-01-01", nil, full())
	g := admin.grant(own.Id, hrRole, departments(production.Id))

	hr := admin.login(kadry.Id)
	move := map[string]any{"from": "2026-11-01", "departmentId": warehouse.Id}
	hr.call("PUT", "/v1/employments/"+emp.Id.String()+"/department", move, etag(1)).expectProblem(t, http.StatusForbidden, "forbidden")
	admin.call("PUT", "/v1/role-assignments/"+g.Id.String()+"/scope", departments(production.Id, warehouse.Id), etag(1)).expect(t, http.StatusOK)
	hr.call("PUT", "/v1/employments/"+emp.Id.String()+"/department", move, etag(1)).expect(t, http.StatusOK)
}

func TestA03EmployeesReadStructureButCannotChangeIt(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	_, _, production := admin.tree()
	anna := admin.person("Anna", nil)
	emp := admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	admin.grant(emp.Id, employeeRole, map[string]any{"kind": "self"})

	employee := admin.login(anna.Id)
	employee.call("GET", "/v1/departments", nil).expect(t, http.StatusOK)
	employee.call("GET", "/v1/holidays/2026", nil).expect(t, http.StatusOK)
	employee.call("GET", "/v1/persons/"+anna.Id.String(), nil).expect(t, http.StatusOK)
	employee.call("POST", "/v1/departments", map[string]any{"name": "X", "startDate": "2026-01-01", "parentId": production.Id}).
		expectProblem(t, http.StatusForbidden, "forbidden")
	employee.call("GET", "/v1/role-assignments?employmentId="+emp.Id.String(), nil).expect(t, http.StatusOK)
	employee.call("GET", "/v1/role-assignments", nil).expectProblem(t, http.StatusForbidden, "forbidden")
}

func TestA04PersonsAreDeletedAfterTheRetentionPeriod(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	old := admin.department("Stara firma", "2000-01-01", nil, ptr("Europe/Warsaw"))
	recent, gone := admin.person("Niedawna", nil), admin.person("Dawna", nil)
	recentEnd, goneEnd := "2023-06-30", "2015-06-30"
	admin.employment(recent.Id, old.Id, "2020-01-01", &recentEnd, full())
	emp := admin.employment(gone.Id, old.Id, "2010-01-01", &goneEnd, full())
	ra := admin.grant(emp.Id, employeeRole, map[string]any{"kind": "self"})
	for _, sql := range []string{
		`INSERT INTO accounts (person_id, identities_version) VALUES ($1, 1)`,
		`INSERT INTO identities (subject, person_id) VALUES ('gone-sub', $1)`,
	} {
		if _, err := admin.pool.Exec(context.Background(), sql, gone.Id); err != nil {
			t.Fatal(err)
		}
	}

	admin.call("DELETE", "/v1/persons/"+recent.Id.String(), nil, etag(1)).expectProblem(t, http.StatusConflict, "retention_period")
	due := into[api.PersonPage](t, admin.call("GET", "/v1/persons/due-for-deletion", nil).expect(t, http.StatusOK))
	if !slices.ContainsFunc(due.Items, func(p api.Person) bool { return p.Id == gone.Id }) ||
		slices.ContainsFunc(due.Items, func(p api.Person) bool { return p.Id == recent.Id }) {
		t.Fatalf("due for deletion = %+v", due.Items)
	}
	admin.call("DELETE", "/v1/persons/"+gone.Id.String(), nil, etag(1)).expect(t, http.StatusNoContent)
	ctx := context.Background()
	if _, err := admin.access.RequestAccount(ctx, gone.Id, 1, "dawna", organization.Opt[string]{}); !errors.Is(err, organization.ErrNotFound) {
		t.Fatalf("account of a person being deleted = %v", err)
	}
	for _, step := range []func(context.Context) error{admin.store.FinishDeletions, admin.access.RevokeDeletedPersons} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(admin.outbox(store.TopicPersons)) == 0 || admin.count(`SELECT count(*) FROM persons WHERE id = $1`, gone.Id) != 1 ||
		admin.count(`SELECT count(*) FROM accounts WHERE person_id = $1`, gone.Id) != 0 {
		t.Fatal("the person must outlive the access")
	}
	if err := admin.store.FinishDeletions(ctx); err != nil {
		t.Fatal(err)
	}
	admin.call("GET", "/v1/persons/"+gone.Id.String(), nil).expectProblem(t, http.StatusNotFound, "not_found")
	if n := admin.count(`SELECT count(*) FROM person_deletions`); n != 0 {
		t.Fatalf("%d deletions left", n)
	}
	for topic, key := range map[string]string{
		store.TopicPersons: gone.Id.String(), store.TopicEmployments: emp.Id.String(),
		store.TopicRoleAssignments: ra.Id.String(), store.TopicIdentities: gone.Id.String(),
	} {
		ps := admin.outbox(topic)
		if l := ps[len(ps)-1]; l.key != key || l.payload != nil {
			t.Errorf("%s: last event %+v is not a tombstone of %s", topic, l, key)
		}
	}
	provider := &fakeProvider{}
	admin.process(provider)
	if !slices.Equal(provider.deleted, []string{"gone-sub"}) {
		t.Fatalf("deleted accounts = %v", provider.deleted)
	}
	admin.login(recent.Id).call("DELETE", "/v1/persons/"+recent.Id.String(), nil, etag(1)).
		expectProblem(t, http.StatusForbidden, "forbidden")
}

func ptr[T any](v T) *T { return &v }

func migratedDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	name := "fresh" + strconv.FormatInt(dbSeq.Add(1), 10)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	p, err := pool(ctx, name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	if err := migrations.Up(ctx, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestA07MigrationAddsReadPermissionsToStarterRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := migratedDatabase(t)
	var perms []string
	if err := p.QueryRow(ctx, `SELECT permissions FROM roles WHERE id = $1`, managerRole).Scan(&perms); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(perms, "person.read") || !slices.Contains(perms, "measures.read") {
		t.Fatalf("manager = %v", perms)
	}
	rows, err := p.Query(ctx, `SELECT payload FROM access.outbox WHERE topic = $1 AND key = $2 ORDER BY id`, store.TopicRoles, []byte(managerRole))
	if err != nil {
		t.Fatal(err)
	}
	var versions []int64
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, last(t, []published{{payload: payload}}, &orgv1.Role{}).GetVersion())
	}
	if !slices.Equal(versions, []int64{1, 2}) {
		t.Fatalf("manager role events = %v", versions)
	}
}

func TestMigrationMovesCorrectionPermissionsBetweenStarterRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := migratedDatabase(t)
	permissionsOf := func(role string) ([]string, int64) {
		var (
			perms   []string
			version int64
		)
		if err := p.QueryRow(ctx, `SELECT permissions, version FROM roles WHERE id = $1`, role).Scan(&perms, &version); err != nil {
			t.Fatal(err)
		}
		return perms, version
	}
	hr, _ := permissionsOf(hrRole)
	if !slices.Contains(hr, "off_plan.approve") {
		t.Fatalf("hr = %v", hr)
	}
	manager, _ := permissionsOf(managerRole)
	if slices.Contains(manager, "off_plan.approve") {
		t.Fatalf("manager = %v", manager)
	}
	employee, version := permissionsOf(employeeRole)
	if len(employee) != 0 || version != 2 {
		t.Fatalf("employee = %v, version %d", employee, version)
	}
	var published int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM access.outbox WHERE topic = $1 AND key = $2`, store.TopicRoles, []byte(employeeRole)).Scan(&published); err != nil {
		t.Fatal(err)
	}
	if published != 2 {
		t.Fatalf("employee role events = %d", published)
	}
}

func TestA20NoEscalationInRolesAndAssignments(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	company, _, production := admin.tree()
	warehouse := admin.department("Magazyn", "2025-01-01", &company.Id, nil)
	anna, bolek, del := admin.person("Anna", nil), admin.person("Bolek", nil), admin.person("Delegat", nil)
	inProduction := admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	inWarehouse := admin.employment(bolek.Id, warehouse.Id, "2026-01-01", nil, full())
	own := admin.employment(del.Id, production.Id, "2026-01-01", nil, full())
	delegateRole := into[api.Role](t, admin.call("POST", "/v1/roles",
		map[string]any{"name": "Delegat", "permissions": []string{"role.manage", "role_assignment.manage"}}).expect(t, http.StatusCreated))
	admin.address(del.Id)
	admin.grant(own.Id, delegateRole.Id.String(), map[string]any{"kind": "organization"})
	managerGrant := admin.grant(own.Id, managerRole, departments(production.Id))

	delegate := admin.login(del.Id)
	assign := func(employment uuid.UUID, scope map[string]any) response {
		body := map[string]any{"employmentId": employment, "roleId": managerRole}
		if scope != nil {
			body["scope"] = scope
		}
		return delegate.call("POST", "/v1/role-assignments", body)
	}
	assign(inWarehouse.Id, nil).expectProblem(t, http.StatusForbidden, "escalation")
	assign(inProduction.Id, map[string]any{"kind": "organization"}).expectProblem(t, http.StatusForbidden, "escalation")
	assign(inProduction.Id, departments(warehouse.Id)).expectProblem(t, http.StatusForbidden, "escalation")
	g := into[api.RoleAssignment](t, assign(inProduction.Id, nil).expect(t, http.StatusCreated))
	delegate.call("PUT", "/v1/role-assignments/"+g.Id.String()+"/scope", departments(company.Id), etag(1)).
		expectProblem(t, http.StatusForbidden, "escalation")
	delegate.call("PUT", "/v1/role-assignments/"+managerGrant.Id.String()+"/scope", departments(company.Id), etag(1)).
		expectProblem(t, http.StatusConflict, "own_assignment")
	delegate.call("DELETE", "/v1/role-assignments/"+managerGrant.Id.String(), nil, etag(1)).
		expectProblem(t, http.StatusConflict, "own_assignment")

	delegate.call("POST", "/v1/roles", map[string]any{"name": "X", "permissions": []string{"person.delete"}}).
		expectProblem(t, http.StatusForbidden, "escalation")
	delegate.call("POST", "/v1/roles", map[string]any{"name": "Y", "permissions": []string{"person.read"}}).
		expect(t, http.StatusCreated)
	wide := into[api.Role](t, admin.call("POST", "/v1/roles", map[string]any{"name": "Szeroka", "permissions": []string{"person.read"}}).
		expect(t, http.StatusCreated))
	admin.grant(inWarehouse.Id, wide.Id.String(), map[string]any{"kind": "organization"})
	delegate.call("PUT", "/v1/roles/"+wide.Id.String(), map[string]any{"name": "Szeroka", "permissions": []string{"person.read", "measures.read"}}, etag(1)).
		expectProblem(t, http.StatusForbidden, "escalation")
	delegate.call("PUT", "/v1/roles/"+delegateRole.Id.String(),
		map[string]any{"name": "Delegat", "permissions": []string{"role.manage"}}, etag(1)).
		expectProblem(t, http.StatusConflict, "own_assignment")
}

func TestA21WhoHasAccessToADepartment(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	company, _, production := admin.tree()
	line := admin.department("Linia 1", "2025-01-01", &production.Id, nil)
	anna, bolek, celina := admin.person("Anna", nil), admin.person("Bolek", nil), admin.person("Celina", nil)
	direct := admin.grant(admin.employment(anna.Id, line.Id, "2026-01-01", nil, full()).Id, managerRole, nil)
	above := admin.grant(admin.employment(bolek.Id, production.Id, "2026-01-01", nil, full()).Id, hrRole, nil)
	noSubtree := map[string]any{"kind": "departments", "departments": []map[string]any{{"departmentId": company.Id, "includeSubtree": false}}}
	admin.grant(admin.employment(celina.Id, company.Id, "2026-01-01", nil, full()).Id, managerRole, noSubtree)

	list := into[[]api.DepartmentAccess](t, admin.call("GET", "/v1/departments/"+line.Id.String()+"/access", nil).expect(t, http.StatusOK))
	via := map[uuid.UUID]string{}
	for _, x := range list {
		via[x.AssignmentId] = string(x.Via)
	}
	if via[direct.Id] != "direct" || via[above.Id] != "ancestor" || len(list) != 3 {
		t.Fatalf("access = %+v", list)
	}
	for _, x := range list {
		if x.Via == "organization" && x.PersonId == celina.Id {
			t.Fatalf("subtree-less grant on the root must not reach Linia 1: %+v", x)
		}
	}
	measures := into[[]api.DepartmentAccess](t, admin.call("GET", "/v1/departments/"+line.Id.String()+"/access?permission=person.delete", nil).expect(t, http.StatusOK))
	for _, x := range measures {
		if x.AssignmentId == direct.Id {
			t.Fatalf("manager role has no person.delete: %+v", measures)
		}
	}
	admin.login(anna.Id).call("GET", "/v1/departments/"+line.Id.String()+"/access", nil).expectProblem(t, http.StatusForbidden, "forbidden")
}

func TestA22AssignmentAuditRecordsChangesAndForgetsDeletedPersons(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	company, _, production := admin.tree()
	anna := admin.person("Anna", nil)
	emp := admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	g := admin.grant(emp.Id, managerRole, nil)
	admin.call("PUT", "/v1/role-assignments/"+g.Id.String()+"/scope", departments(company.Id), etag(1)).expect(t, http.StatusOK)
	admin.call("DELETE", "/v1/role-assignments/"+g.Id.String(), nil, etag(2)).expect(t, http.StatusNoContent)
	role := into[api.Role](t, admin.call("POST", "/v1/roles", map[string]any{"name": "R", "permissions": []string{"person.read"}}).
		expect(t, http.StatusCreated))

	page := into[api.AuditPage](t, admin.call("GET", "/v1/assignment-audit?personId="+anna.Id.String(), nil).expect(t, http.StatusOK))
	if len(page.Items) != 3 || page.Items[0].After != nil || page.Items[2].Before != nil || page.Items[1].Before == nil ||
		page.Items[0].ActorPersonId == nil || *page.Items[0].SubjectPersonId != anna.Id {
		t.Fatalf("audit of Anna = %+v", page.Items)
	}
	first := into[api.AuditPage](t, admin.call("GET", "/v1/assignment-audit?limit=1", nil).expect(t, http.StatusOK))
	if len(first.Items) != 1 || first.Items[0].TargetId != role.Id || first.Items[0].Kind != api.AuditEntryKindRole || first.NextCursor == nil {
		t.Fatalf("newest entry = %+v", first)
	}
	admin.login(anna.Id).call("GET", "/v1/assignment-audit", nil).expectProblem(t, http.StatusForbidden, "forbidden")

	bolek := admin.person("Bolek", nil)
	end := "2026-11-30"
	bolekEmp := admin.employment(bolek.Id, production.Id, "2026-01-01", &end, full())
	delegat := into[api.Role](t, admin.call("POST", "/v1/roles", map[string]any{"name": "Delegat", "permissions": []string{"role_assignment.manage", "person.read"}}).
		expect(t, http.StatusCreated))
	admin.address(bolek.Id)
	admin.grant(bolekEmp.Id, delegat.Id.String(), map[string]any{"kind": "organization"})
	czytelnik := into[api.Role](t, admin.call("POST", "/v1/roles", map[string]any{"name": "Czytelnik", "permissions": []string{"person.read"}}).
		expect(t, http.StatusCreated))
	admin.login(bolek.Id).grant(emp.Id, czytelnik.Id.String(), map[string]any{"kind": "organization"})

	admin.advance(11 * 365 * 24 * time.Hour)
	admin.call("DELETE", "/v1/persons/"+bolek.Id.String(), nil, etag(1)).expect(t, http.StatusNoContent)
	admin.finishDeletions()

	boleks := into[api.AuditPage](t, admin.call("GET", "/v1/assignment-audit?personId="+bolek.Id.String(), nil).expect(t, http.StatusOK))
	if len(boleks.Items) != 0 {
		t.Fatalf("audit of deleted Bolek = %+v", boleks.Items)
	}
	annas := into[api.AuditPage](t, admin.call("GET", "/v1/assignment-audit?personId="+anna.Id.String(), nil).expect(t, http.StatusOK))
	byBolek := 0
	for _, x := range annas.Items {
		if x.ActorPersonId != nil && *x.ActorPersonId == bolek.Id {
			byBolek++
			if x.SubjectPersonId == nil || *x.SubjectPersonId != anna.Id {
				t.Fatalf("entry by Bolek = %+v", annas.Items)
			}
		}
	}
	if byBolek != 1 || len(annas.Items) != 4 {
		t.Fatalf("audit of Anna = %+v", annas.Items)
	}
}

func TestMigrateKeepsTheAdministratorRoleOnTheWholeCatalog(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE roles SET permissions = array_remove(permissions, 'policy.edit_past') WHERE id = $1`, store.AdministratorRole); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(ctx, e.pool); err != nil {
		t.Fatal(err)
	}
	var granted []string
	if err := e.pool.QueryRow(ctx, `SELECT permissions FROM roles WHERE id = $1`, store.AdministratorRole).Scan(&granted); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(granted, "policy.edit_past") || len(granted) != len(permissions.All) {
		t.Fatalf("administrator = %v", granted)
	}
}
