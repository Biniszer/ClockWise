package http

import (
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

var errForbidden = errors.New("forbidden")

var readPerson = []string{"person.read", "person.manage"}

func (a API) access(r *http.Request) (store.Access, error) {
	actor, ok := auth.Person(r.Context())
	if !ok {
		return store.Access{}, errForbidden
	}
	return a.store.Access(r.Context(), actor)
}

func allow(ok bool) error {
	if !ok {
		return errForbidden
	}
	return nil
}

func (a API) organizationWide(r *http.Request, permission string) error {
	acc, err := a.access(r)
	if err != nil {
		return err
	}
	return allow(acc.Organization(permission))
}

func (a API) person(r *http.Request, id uuid.UUID, self bool, permissions ...string) error {
	acc, err := a.access(r)
	if err != nil {
		return err
	}
	if self && id == acc.Actor {
		return nil
	}
	ok, err := a.store.CoversPerson(r.Context(), acc, id, permissions...)
	if err != nil {
		return err
	}
	return allow(ok)
}

func (a API) employment(r *http.Request, e organization.Employment, permission string, days ...organization.Date) error {
	acc, err := a.access(r)
	if err != nil {
		return err
	}
	for _, d := range days {
		if !acc.Covers(permission, e, d) {
			return errForbidden
		}
	}
	return nil
}

func (a API) readEmployment(r *http.Request, e organization.Employment) error {
	acc, err := a.access(r)
	if err != nil {
		return err
	}
	if e.PersonID == acc.Actor {
		return nil
	}
	for _, p := range readPerson {
		if acc.Covers(p, e, acc.Today()) {
			return nil
		}
	}
	return errForbidden
}

const manageEmployment = "employment.manage"

func sameDay(day func() organization.Date) func(store.Access, organization.Employment, organization.Employment) bool {
	return func(acc store.Access, before, _ organization.Employment) bool {
		return acc.Covers(manageEmployment, before, day())
	}
}

func (a API) listEmployments(r *http.Request, f store.EmploymentFilter) error {
	if f.PersonID != nil {
		return a.person(r, *f.PersonID, true, readPerson...)
	}
	acc, err := a.access(r)
	if err != nil {
		return err
	}
	day := acc.Today()
	if f.DepartmentID != nil {
		day = f.On
	}
	for _, p := range readPerson {
		all, ids := acc.Departments(p, day)
		if all || f.DepartmentID != nil && slices.Contains(ids, *f.DepartmentID) {
			return nil
		}
	}
	return errForbidden
}

func (a API) ownOrManage(r *http.Request, employment uuid.UUID) error {
	acc, err := a.access(r)
	if err != nil {
		return err
	}
	if acc.Organization("role_assignment.manage") {
		return nil
	}
	e, err := a.store.GetEmployment(r.Context(), employment)
	if err != nil {
		return err
	}
	return allow(e.PersonID == acc.Actor)
}

// notOwn refuses changes of the actor's own role assignments (brief 52).
func (a API) notOwn(r *http.Request, employment uuid.UUID) (store.Access, organization.Employment, error) {
	acc, err := a.access(r)
	if err != nil {
		return store.Access{}, organization.Employment{}, err
	}
	e, err := a.store.GetEmployment(r.Context(), employment)
	if err != nil {
		return store.Access{}, organization.Employment{}, err
	}
	if e.PersonID == acc.Actor {
		return store.Access{}, organization.Employment{}, organization.ErrOwnAssignment
	}
	return acc, e, nil
}

// grantable: no escalation (brief 52) — every permission of the role within the actor's own scope of it; nil scope =
// the default one the store will assign.
func (a API) grantable(r *http.Request, employment, role uuid.UUID, s *organization.Scope) error {
	acc, e, err := a.notOwn(r, employment)
	if err != nil {
		return err
	}
	ro, err := a.store.GetRole(r.Context(), role)
	if err != nil {
		return err
	}
	effective := organization.DefaultScope(e, acc.Today())
	if s != nil {
		effective = *s
	}
	for _, p := range ro.Permissions {
		if !acc.CoversScope(p, effective, e) {
			return organization.ErrEscalation
		}
	}
	return nil
}

// roleChange: no permission the actor does not hold may be added to a role, nor one the actor holds more narrowly than
// an existing assignment of the role reaches; no role the actor holds may change (brief 52). id is nil for a new role.
func (a API) roleChange(r *http.Request, id *uuid.UUID, added []string) error {
	acc, err := a.access(r)
	if err != nil {
		return err
	}
	var before []string
	if id != nil {
		if acc.HoldsRole(*id) {
			return organization.ErrOwnAssignment
		}
		ro, err := a.store.GetRole(r.Context(), *id)
		if err != nil {
			return err
		}
		before = ro.Permissions
	}
	held := acc.Permissions()
	for _, p := range added {
		// unknown permissions are left to the store (422 unknown_permission)
		if slices.Contains(permissions.All, p) && !slices.Contains(before, p) && !slices.Contains(held, p) {
			return organization.ErrEscalation
		}
		if id != nil && slices.Contains(permissions.All, p) && !slices.Contains(before, p) {
			if err := a.coversAssignmentsOf(r, acc, *id, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// coversAssignmentsOf: the actor covers permission in the scope of every assignment of the role.
// One employment read per assignment; batch it if roles get thousands of assignments.
func (a API) coversAssignmentsOf(r *http.Request, acc store.Access, role uuid.UUID, permission string) error {
	pg := store.Page{Limit: 500}
	for {
		list, cursor, err := a.store.ListRoleAssignments(r.Context(), store.RoleAssignmentFilter{RoleID: &role}, pg)
		if err != nil {
			return err
		}
		for _, ra := range list {
			e, err := a.store.GetEmployment(r.Context(), ra.EmploymentID)
			if err != nil {
				return err
			}
			if !acc.CoversScope(permission, ra.Scope, e) {
				return organization.ErrEscalation
			}
		}
		if cursor == "" {
			return nil
		}
		pg.Cursor = cursor
	}
}
