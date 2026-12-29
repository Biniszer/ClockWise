package http

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	commonv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/schedules/internal/store"
)

func TestEmploymentMovedToAnotherPersonCarriesNoGrants(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	root := e.root
	boss, thief := e.person("boss"), e.person("thief")
	job := e.employment(boss, root, nil)
	e.grant(job, organizationScope(), "person.read")
	grants := func(person uuid.UUID) int {
		rows, err := db.New(e.pool).GrantsOfPerson(context.Background(), person)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	if n := grants(boss); n != 1 {
		t.Fatalf("holder has %d grants, want 1", n)
	}
	start := &commonv1.Date{Year: 2025, Month: 1, Day: 1}
	e.feed(store.TopicEmployments, job, &orgv1.Employment{
		Id: job.String(), PersonId: thief.String(), StartDate: start,
		Department: []*orgv1.DepartmentEntry{{From: start, DepartmentId: root.String()}}, Version: 2,
	})
	if n := grants(thief) + grants(boss); n != 0 {
		t.Fatalf("moved employment carries %d grants", n)
	}
	assignment := uuid.Must(uuid.NewV7())
	unbound := &orgv1.RoleAssignment{
		Id: assignment.String(), EmploymentId: job.String(), RoleId: uuid.NewString(), Version: 1,
		Scope: &orgv1.Scope{Kind: &orgv1.Scope_Organization{Organization: &orgv1.OrganizationScope{}}},
	}
	role := uuid.MustParse(unbound.RoleId)
	e.feed(store.TopicRoles, role, &orgv1.Role{Id: role.String(), Name: "unbound", Permissions: []string{"person.manage"}, Version: 1})
	e.feed(store.TopicRoleAssignment, assignment, unbound)
	if n := grants(thief); n != 0 {
		t.Fatalf("assignment without a person carries %d grants", n)
	}
	unbound.PersonId, unbound.Version = proto.String(thief.String()), 2
	e.feed(store.TopicRoleAssignment, assignment, unbound)
	if n := grants(thief); n != 1 {
		t.Fatalf("assignment bound to its person carries %d grants, want 1", n)
	}
}
