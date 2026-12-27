package organization

import (
	"slices"
	"strings"

	"github.com/google/uuid"
)

type Role struct {
	ID          uuid.UUID
	Name        string
	Permissions []string
	Version     int64
}

func NewRole(id uuid.UUID, name string, permissions, catalog []string) (Role, error) {
	r := Role{ID: id, Version: 1}
	if err := r.Set(name, permissions, catalog); err != nil {
		return Role{}, err
	}
	return r, nil
}

func (r *Role) Set(name string, permissions, catalog []string) error {
	if name == "" {
		return invalid("name is required")
	}
	var unknown []string
	for _, p := range permissions {
		if !slices.Contains(catalog, p) {
			unknown = append(unknown, p)
		}
	}
	if len(unknown) > 0 {
		return rule(CodeUnknownPermission, "%s", strings.Join(unknown, ", "))
	}
	perms := slices.Clone(permissions)
	slices.Sort(perms)
	r.Name, r.Permissions = name, slices.Compact(perms)
	return nil
}

type ScopeKind string

const (
	ScopeSelf         ScopeKind = "self"
	ScopeOrganization ScopeKind = "organization"
	ScopeDepartments  ScopeKind = "departments"
)

type DepartmentScope struct {
	DepartmentID   uuid.UUID `json:"departmentId"`
	IncludeSubtree bool      `json:"includeSubtree"`
}

type Scope struct {
	Kind        ScopeKind         `json:"kind"`
	Departments []DepartmentScope `json:"departments,omitempty"`
}

func NewScope(kind ScopeKind, departments []DepartmentScope) (Scope, error) {
	switch kind {
	case ScopeSelf, ScopeOrganization:
		if len(departments) > 0 {
			return Scope{}, invalid("departments are allowed only for scope kind departments")
		}
	case ScopeDepartments:
		if len(departments) == 0 {
			return Scope{}, invalid("scope kind departments needs at least one department")
		}
	default:
		return Scope{}, invalid("unknown scope kind %q", kind)
	}
	return Scope{Kind: kind, Departments: departments}, nil
}

type RoleAssignment struct {
	ID           uuid.UUID
	EmploymentID uuid.UUID
	PersonID     uuid.UUID
	RoleID       uuid.UUID
	Scope        Scope
	Version      int64
}

func DefaultScope(e Employment, today Date) Scope {
	department, _ := e.Axes.Department.At(max(today, e.Start))
	return Scope{Kind: ScopeDepartments, Departments: []DepartmentScope{{DepartmentID: department, IncludeSubtree: true}}}
}
