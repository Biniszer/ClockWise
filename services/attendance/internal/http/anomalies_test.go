package http

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/services/attendance/gen/api"
	commonv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
)

func since2020() *commonv1.Date { return &commonv1.Date{Year: 2020, Month: 1, Day: 1} }

func (e env) unit(parent *uuid.UUID) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	entry := &orgv1.ParentEntry{From: since2020()}
	if parent != nil {
		p := parent.String()
		entry.ParentId = &p
	}
	e.feed(store.TopicDepartments, id, &orgv1.Department{Id: id.String(), Name: "d", Parent: []*orgv1.ParentEntry{entry}, Version: 1})
	return id
}

func (e env) employee(subject string, department uuid.UUID) (uuid.UUID, uuid.UUID) {
	e.t.Helper()
	person := uuid.Must(uuid.NewV7())
	e.feed(store.TopicPersons, person, &orgv1.Person{Id: person.String(), FirstName: "Anna", LastName: subject, Version: 1})
	e.feed(store.TopicIdentities, person, &orgv1.Identities{PersonId: person.String(), Subjects: []string{subject}, Version: 1})
	employment := uuid.Must(uuid.NewV7())
	e.feed(store.TopicEmployments, employment, &orgv1.Employment{Id: employment.String(), PersonId: person.String(), StartDate: since2020(),
		Department: []*orgv1.DepartmentEntry{{From: since2020(), DepartmentId: department.String()}}, Version: 1})
	return person, employment
}

func (e env) reportsRole(employment uuid.UUID, department uuid.UUID) {
	e.t.Helper()
	role, assignment := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	e.feed(store.TopicRoles, role, &orgv1.Role{Id: role.String(), Name: "r", Permissions: []string{store.PermissionReports}, Version: 1})
	e.feed(store.TopicRoleAssignment, assignment, &orgv1.RoleAssignment{Id: assignment.String(), EmploymentId: employment.String(), PersonId: proto.String(e.holder(employment).String()),
		RoleId: role.String(), Version: 1, Scope: &orgv1.Scope{Kind: &orgv1.Scope_Departments{Departments: &orgv1.DepartmentsScope{
			Entries: []*orgv1.DepartmentScope{{DepartmentId: department.String(), IncludeSubtree: true}}}}}})
}

func TestAnomaliesShowOnlyFlaggedEventsInTheCallersScope(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	root := e.unit(nil)
	production, warehouse := e.unit(&root), e.unit(&root)
	a, b := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil), e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	worker, _ := e.employee("worker", production)
	stranger, _ := e.employee("stranger", warehouse)
	for _, p := range []uuid.UUID{worker, stranger} {
		badge := e.badge(p, 1, nil)
		e.submit(a, e.scan(p, badge, at(8, 0)))
		e.submit(b, e.scan(p, badge, at(8, 4)), e.scan(p, badge, at(9, 30)))
	}
	_, bossJob := e.employee("boss", production)
	e.reportsRole(bossJob, production)
	e.employee("nobody", production)
	path := "/v1/anomalies?from=2026-11-02&to=2026-11-02"

	e.call("GET", path, token("nobody"), nil).expect(t, http.StatusForbidden)
	page := into[api.Anomalies](t, e.call("GET", path+"&limit=1", token("boss"), nil).expect(t, http.StatusOK))
	if len(page.Items) != 1 || page.NextCursor == nil || page.Items[0].PersonId != worker || page.Items[0].LastName != "worker" ||
		page.Items[0].DeviceId == nil || *page.Items[0].DeviceId != a {
		t.Fatalf("first page = %+v", page)
	}
	rest := into[api.Anomalies](t, e.call("GET", path+"&cursor="+*page.NextCursor, token("boss"), nil).expect(t, http.StatusOK))
	if len(rest.Items) != 1 || rest.Items[0].PersonId != worker || *rest.Items[0].DeviceId != b || rest.NextCursor != nil {
		t.Fatalf("second page = %+v", rest)
	}
	none := into[api.Anomalies](t, e.call("GET", "/v1/anomalies?from=2026-11-03&to=2026-11-30", token("boss"), nil).expect(t, http.StatusOK))
	if len(none.Items) != 0 {
		t.Fatalf("other days = %+v", none)
	}
}

func (e env) holder(employment uuid.UUID) uuid.UUID {
	e.t.Helper()
	var person uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT person_id FROM employments_copy WHERE id = $1`, employment).Scan(&person); err != nil {
		e.t.Fatal(err)
	}
	return person
}
