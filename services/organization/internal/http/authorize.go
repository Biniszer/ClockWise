package http

import (
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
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
