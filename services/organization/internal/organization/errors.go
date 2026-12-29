package organization

import (
	"errors"
	"fmt"

	"github.com/google/uuid"
)

var (
	ErrNotFound             = errors.New("not found")
	ErrVersionConflict      = errors.New("version conflict")
	ErrPreconditionRequired = errors.New("precondition required")
	ErrEmployeeNumberTaken  = errors.New("employee number taken")
	ErrRoleInUse            = errors.New("role in use")
	ErrRoleNameTaken        = errors.New("role name taken")
	ErrAdministratorExists  = errors.New("an administrator already exists")
	ErrNoRootDepartment     = errors.New("no root department")
	ErrEscalation           = errors.New("escalation")
	ErrOwnAssignment        = errors.New("own assignment")
	ErrEditPastForbidden    = errors.New("edit past forbidden")
	ErrImportTooLarge       = errors.New("import too large")
	ErrImportChanged        = errors.New("import changed")
	ErrConfirmation         = errors.New("confirmation refused")
	ErrRequestClosed        = errors.New("access request closed")
	ErrOwnRequest           = errors.New("own access request")
	ErrOwnAccount           = errors.New("own account")
	ErrNotAdministrator     = errors.New("the person is not an administrator")
)

type InvalidError struct{ Reason string }

func (e *InvalidError) Error() string { return e.Reason }

func invalid(format string, args ...any) error {
	return &InvalidError{Reason: fmt.Sprintf(format, args...)}
}

type RuleError struct {
	Code   string
	Detail string
}

func (e *RuleError) Error() string { return e.Code + ": " + e.Detail }

func rule(code, format string, args ...any) error {
	return &RuleError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

const (
	CodeDateOutsideLifetime  = "date_outside_lifetime"
	CodeDepartmentNotStarted = "department_not_started"
	CodeDepartmentCycle      = "department_cycle"
	CodeMultipleRoots        = "multiple_roots"
	CodeRootTimeZoneMissing  = "root_time_zone_missing"
	CodeUnknownPermission    = "unknown_permission"
)

type Warning struct {
	Code              string
	Date              Opt[Date]
	RoleAssignmentIDs []uuid.UUID
}

const (
	WarningFteSumExceedsOne        = "fte_sum_exceeds_one"
	WarningRoleAssignmentsToReview = "role_assignments_to_review"
)

var (
	ErrLoginTaken         = rule("login_taken", "the login is already used by another person")
	ErrLoginImmutable     = rule("login_immutable", "the login does not change once the account exists")
	ErrAdministratorEmail = rule("administrator_email_missing", "an administrator needs an email address for notifications")
	ErrAccountNotReady    = rule("account_not_ready", "the account is not created in the identity provider yet")
)
