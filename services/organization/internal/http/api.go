package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"go.opentelemetry.io/otel/trace"

	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

type API struct {
	store   *store.Store
	pairing Pairing
	limiter *limiter
	replay  http.Handler
}

var _ api.ServerInterface = API{}

const (
	defaultLimit = 50
	maxLimit     = 500
)

func problem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	p := api.Problem{
		Type:    "about:blank",
		Title:   http.StatusText(status),
		Status:  status,
		Code:    code,
		TraceId: trace.SpanContextFromContext(r.Context()).TraceID().String(),
	}
	if detail != "" {
		p.Detail = &detail
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		invalid    *organization.InvalidError
		broken     *organization.RuleError
		retention  *store.RetentionError
		provider   *store.ProviderError
		activation *store.ActivationError
		pending    *store.PendingError
	)
	switch {
	case errors.As(err, &pending):
		reply(w, http.StatusAccepted, 0, toChallenge(pending))
	case errors.Is(err, organization.ErrConfirmation):
		slog.WarnContext(r.Context(), "confirmation refused", "error", err)
		problem(w, r, http.StatusForbidden, "confirmation_refused", "")
	case errors.Is(err, organization.ErrRequestClosed):
		problem(w, r, http.StatusConflict, "request_closed", "")
	case errors.Is(err, organization.ErrOwnRequest):
		problem(w, r, http.StatusConflict, "own_request", "")
	case errors.Is(err, organization.ErrOwnAccount):
		problem(w, r, http.StatusConflict, "own_account", "")
	case errors.As(err, &invalid):
		problem(w, r, http.StatusBadRequest, "validation", invalid.Reason)
	case errors.As(err, &broken):
		problem(w, r, http.StatusUnprocessableEntity, broken.Code, broken.Detail)
	case errors.Is(err, organization.ErrNotFound):
		problem(w, r, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, organization.ErrVersionConflict):
		problem(w, r, http.StatusPreconditionFailed, "version_conflict", "")
	case errors.Is(err, organization.ErrPreconditionRequired):
		problem(w, r, http.StatusPreconditionRequired, "precondition_required", "If-Match header is required")
	case errors.Is(err, organization.ErrEmployeeNumberTaken):
		problem(w, r, http.StatusConflict, "employee_number_taken", "")
	case errors.Is(err, organization.ErrRoleNameTaken):
		problem(w, r, http.StatusConflict, "role_name_taken", "")
	case errors.Is(err, organization.ErrEscalation):
		problem(w, r, http.StatusForbidden, "escalation", "")
	case errors.Is(err, organization.ErrEditPastForbidden):
		problem(w, r, http.StatusForbidden, "edit_past_forbidden", "")
	case errors.Is(err, organization.ErrImportTooLarge):
		problem(w, r, http.StatusRequestEntityTooLarge, "import_too_large", fmt.Sprintf("at most %d rows and %d MiB", organization.ImportMaxRows, organization.ImportMaxBytes>>20))
	case errors.Is(err, organization.ErrImportChanged):
		problem(w, r, http.StatusConflict, "import_changed", "the counts differ from the acknowledged preview")
	case errors.Is(err, organization.ErrOwnAssignment):
		problem(w, r, http.StatusConflict, "own_assignment", "")
	case errors.Is(err, organization.ErrRoleInUse):
		problem(w, r, http.StatusConflict, "role_in_use", "")
	case errors.Is(err, organization.ErrNoSigningKey):
		problem(w, r, http.StatusConflict, "no_signing_key", "")
	case errors.Is(err, organization.ErrBadgeRevoked):
		problem(w, r, http.StatusConflict, "badge_revoked", "")
	case errors.Is(err, organization.ErrDeviceBlocked):
		problem(w, r, http.StatusConflict, "device_blocked", "")
	case errors.Is(err, organization.ErrInvalidDeviceTransition):
		problem(w, r, http.StatusConflict, "invalid_device_transition", "")
	case errors.Is(err, organization.ErrInvalidPairingCode):
		problem(w, r, http.StatusUnauthorized, "invalid_pairing_code", "")
	case errors.As(err, &activation):
		var refused interface{ Permanent() bool }
		if errors.As(err, &refused) && refused.Permanent() {
			slog.ErrorContext(r.Context(), "identity provider refused the activation code", "error", err)
			problem(w, r, http.StatusUnprocessableEntity, "idp_rejected", "")
			return
		}
		slog.ErrorContext(r.Context(), "identity provider unavailable for the activation code", "error", err)
		problem(w, r, http.StatusServiceUnavailable, "idp_unavailable", "")
	case errors.As(err, &provider):
		slog.ErrorContext(r.Context(), "identity provider failed", "error", err)
		problem(w, r, http.StatusBadGateway, "identity_provider_unavailable", "")
	case errors.Is(err, errForbidden):
		problem(w, r, http.StatusForbidden, "forbidden", "")
	case errors.As(err, &retention):
		problem(w, r, http.StatusConflict, "retention_period", retention.Error())
	default:
		slog.ErrorContext(r.Context(), "request failed", "error", err)
		problem(w, r, http.StatusInternalServerError, "internal", "")
	}
}

func badRequest(w http.ResponseWriter, r *http.Request, err error) {
	problem(w, r, http.StatusBadRequest, "validation", err.Error())
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return &organization.InvalidError{Reason: "invalid request body: " + err.Error()}
	}
	return nil
}

func reply(w http.ResponseWriter, status int, version int64, body any) {
	w.Header().Set("Content-Type", "application/json")
	if version > 0 {
		w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(version, 10)))
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func ifMatch(header *string) (int64, error) {
	if header == nil {
		return 0, organization.ErrPreconditionRequired
	}
	v := strings.Trim(strings.TrimPrefix(strings.TrimSpace(*header), "W/"), `"`)
	version, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, organization.ErrVersionConflict
	}
	return version, nil
}

func page(limit *int, cursor *string) (store.Page, error) {
	p := store.Page{Limit: defaultLimit}
	if limit != nil {
		if *limit < 1 || *limit > maxLimit {
			return store.Page{}, &organization.InvalidError{Reason: fmt.Sprintf("limit must be between 1 and %d", maxLimit)}
		}
		p.Limit = *limit
	}
	if cursor != nil {
		p.Cursor = *cursor
	}
	return p, nil
}

func nextCursor(c string) *string {
	if c == "" {
		return nil
	}
	return &c
}

func date(d openapi_types.Date) organization.Date { return organization.DateOf(d.Time) }

func apiDate(d organization.Date) openapi_types.Date { return openapi_types.Date{Time: d.Time()} }

func optDate(d *openapi_types.Date) organization.Opt[organization.Date] {
	if d == nil {
		return organization.Opt[organization.Date]{}
	}
	return organization.Some(date(*d))
}

func apiOptDate(d organization.Opt[organization.Date]) *openapi_types.Date {
	if !d.Valid {
		return nil
	}
	v := apiDate(d.Value)
	return &v
}

func toPerson(p organization.Person) api.Person {
	return api.Person{
		Id: p.ID, FirstName: p.FirstName, LastName: p.LastName,
		Email: p.Email.Ptr(), EmployeeNumber: p.EmployeeNumber.Ptr(), Version: p.Version,
		AccountState: api.PersonAccountState(p.Account), AccountError: p.AccountError.Ptr(), AccountEmail: p.AccountEmail.Ptr(), Login: p.Login.Ptr(),
	}
}

func personData(in api.PersonInput) organization.PersonData {
	return organization.PersonData{
		FirstName: in.FirstName, LastName: in.LastName,
		Email: organization.OptOf(in.Email), EmployeeNumber: organization.OptOf(in.EmployeeNumber),
	}
}

func (a API) CreatePerson(w http.ResponseWriter, r *http.Request) {
	acc, err := a.access(r)
	if err == nil {
		err = allow(acc.Anywhere("person.manage"))
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	var in api.PersonInput
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	p, err := a.store.CreatePerson(r.Context(), personData(in))
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, p.Version, toPerson(p))
}

func (a API) GetPerson(w http.ResponseWriter, r *http.Request, id api.Id) {
	if err := a.person(r, id, true, readPerson...); err != nil {
		fail(w, r, err)
		return
	}
	p, err := a.store.GetPerson(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, p.Version, toPerson(p))
}

func (a API) UpdatePerson(w http.ResponseWriter, r *http.Request, id api.Id, params api.UpdatePersonParams) {
	if err := a.person(r, id, false, "person.manage"); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	var in api.PersonInput
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	p, err := a.store.UpdatePerson(r.Context(), id, version, personData(in))
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, p.Version, toPerson(p))
}

const maxIDs = 500

func (a API) ListPersons(w http.ResponseWriter, r *http.Request, params api.ListPersonsParams) {
	pg, err := page(params.Limit, params.Cursor)
	if err != nil {
		fail(w, r, err)
		return
	}
	q := ""
	if params.Q != nil {
		q = *params.Q
	}
	acc, err := a.access(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	var ids []uuid.UUID
	if params.Id != nil {
		if q != "" || params.Cursor != nil || len(*params.Id) == 0 || len(*params.Id) > maxIDs {
			fail(w, r, &organization.InvalidError{Reason: fmt.Sprintf("id takes 1 to %d persons, without q and cursor", maxIDs)})
			return
		}
		ids = *params.Id
		pg.Limit = len(ids)
	}
	persons, cursor, err := a.store.ListPersons(r.Context(), acc.Visibility(acc.Today(), readPerson...), q, ids, pg)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.PersonPage{Items: make([]api.Person, 0, len(persons)), NextCursor: nextCursor(cursor)}
	for _, p := range persons {
		out.Items = append(out.Items, toPerson(p))
	}
	reply(w, http.StatusOK, 0, out)
}

func fte(in api.Fte) (organization.Fte, error) {
	var f *organization.Fraction
	if in.Fraction != nil {
		f = &organization.Fraction{Numerator: in.Fraction.Numerator, Denominator: in.Fraction.Denominator}
	}
	return organization.NewFte(f, in.WeeklyMinutes)
}

func apiFte(f organization.Fte) api.Fte {
	if f.WeeklyMinutes > 0 {
		m := f.WeeklyMinutes
		return api.Fte{WeeklyMinutes: &m}
	}
	return api.Fte{Fraction: &api.Fraction{Numerator: f.Fraction.Numerator, Denominator: f.Fraction.Denominator}}
}

func toEmployment(e organization.Employment) api.Employment {
	out := api.Employment{
		Id: e.ID, PersonId: e.PersonID, StartDate: apiDate(e.Start), EndDate: apiOptDate(e.End), Version: e.Version,
		Department:               make([]api.DepartmentEntry, 0, len(e.Axes.Department)),
		Fte:                      make([]api.FteEntry, 0, len(e.Axes.Fte)),
		FullTimeNorm:             make([]api.FullTimeNormEntry, 0, len(e.Axes.FullTimeNorm)),
		AdditionalHoursThreshold: make([]api.ThresholdEntry, 0, len(e.Axes.AdditionalHoursThreshold)),
	}
	for _, d := range e.Axes.Department {
		out.Department = append(out.Department, api.DepartmentEntry{From: apiDate(d.From), DepartmentId: d.Value})
	}
	for _, f := range e.Axes.Fte {
		out.Fte = append(out.Fte, api.FteEntry{From: apiDate(f.From), Fte: apiFte(f.Value)})
	}
	for _, n := range e.Axes.FullTimeNorm {
		out.FullTimeNorm = append(out.FullTimeNorm, api.FullTimeNormEntry{
			From: apiDate(n.From), DailyMinutes: n.Value.DailyMinutes, WeeklyMinutes: n.Value.WeeklyMinutes,
		})
	}
	for _, t := range e.Axes.AdditionalHoursThreshold {
		out.AdditionalHoursThreshold = append(out.AdditionalHoursThreshold, api.ThresholdEntry{From: apiDate(t.From), Minutes: t.Value.Ptr()})
	}
	return out
}

type employmentWritten struct {
	api.Employment
	Warnings []api.Warning `json:"warnings"`
}

func written(e organization.Employment, warnings []organization.Warning) employmentWritten {
	out := employmentWritten{Employment: toEmployment(e), Warnings: make([]api.Warning, 0, len(warnings))}
	for _, w := range warnings {
		aw := api.Warning{Code: api.WarningCode(w.Code), Date: apiOptDate(w.Date)}
		if len(w.RoleAssignmentIDs) > 0 {
			ids := w.RoleAssignmentIDs
			aw.RoleAssignmentIds = &ids
		}
		out.Warnings = append(out.Warnings, aw)
	}
	return out
}

func (a API) CreateEmployment(w http.ResponseWriter, r *http.Request) {
	var in api.EmploymentCreate
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	f, err := fte(in.Fte)
	if err != nil {
		fail(w, r, err)
		return
	}
	input := store.EmploymentInput{
		PersonID: in.PersonId, Start: date(in.StartDate), End: optDate(in.EndDate), DepartmentID: in.DepartmentId,
		Fte: f, Threshold: organization.OptOf(in.AdditionalHoursThreshold),
	}
	if in.FullTimeNorm != nil {
		norm, err := organization.NewNorm(in.FullTimeNorm.DailyMinutes, in.FullTimeNorm.WeeklyMinutes)
		if err != nil {
			fail(w, r, err)
			return
		}
		input.Norm = organization.Some(norm)
	}
	draft := organization.Employment{
		ID: uuid.New(), PersonID: input.PersonID, Start: input.Start, End: input.End,
		Axes: organization.EmploymentAxes{Department: organization.Starting(input.Start, input.DepartmentID)},
	}
	if err := a.employment(r, draft, "employment.manage", input.Start); err != nil {
		fail(w, r, err)
		return
	}
	e, warnings, err := a.store.CreateEmployment(r.Context(), input)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, e.Version, written(e, warnings))
}

func (a API) GetEmployment(w http.ResponseWriter, r *http.Request, id api.Id) {
	e, err := a.store.GetEmployment(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.readEmployment(r, e); err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, e.Version, toEmployment(e))
}

func (a API) ListEmployments(w http.ResponseWriter, r *http.Request, params api.ListEmploymentsParams) {
	pg, err := page(params.Limit, params.Cursor)
	if err != nil {
		fail(w, r, err)
		return
	}
	filter := store.EmploymentFilter{PersonID: params.PersonId, DepartmentID: params.DepartmentId}
	switch {
	case params.PersonId != nil && params.DepartmentId != nil:
		badRequest(w, r, errors.New("personId and departmentId cannot be combined"))
		return
	case params.DepartmentId != nil && params.On == nil:
		badRequest(w, r, errors.New("departmentId needs on"))
		return
	case params.On != nil:
		filter.On = date(*params.On)
	}
	if err := a.listEmployments(r, filter); err != nil {
		fail(w, r, err)
		return
	}
	list, cursor, err := a.store.ListEmployments(r.Context(), filter, pg)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.EmploymentPage{Items: make([]api.Employment, 0, len(list)), NextCursor: nextCursor(cursor)}
	for _, e := range list {
		out.Items = append(out.Items, toEmployment(e))
	}
	reply(w, http.StatusOK, 0, out)
}

func (a API) updateEmployment(w http.ResponseWriter, r *http.Request, id api.Id, header *string, body any, change func(*organization.Employment) error, rule func(acc store.Access, before, after organization.Employment) bool) {
	version, err := ifMatch(header)
	if err != nil {
		fail(w, r, err)
		return
	}
	acc, err := a.access(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := decode(r, body); err != nil {
		fail(w, r, err)
		return
	}
	e, warnings, err := a.store.UpdateEmployment(r.Context(), id, version, func(e *organization.Employment) error {
		before := *e
		if err := change(e); err != nil {
			return err
		}
		return allow(rule(acc, before, *e))
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, e.Version, written(e, warnings))
}

func (a API) SetEmploymentDates(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetEmploymentDatesParams) {
	var in api.EmploymentDates
	a.updateEmployment(w, r, id, params.IfMatch, &in, func(e *organization.Employment) error {
		return e.SetDates(date(in.StartDate), optDate(in.EndDate))
	}, func(acc store.Access, before, after organization.Employment) bool {
		return acc.Covers(manageEmployment, before, before.Start) && acc.Covers(manageEmployment, after, after.Start)
	})
}

func (a API) SetEmploymentDepartment(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetEmploymentDepartmentParams) {
	var in api.DepartmentChange
	a.updateEmployment(w, r, id, params.IfMatch, &in, func(e *organization.Employment) error {
		return e.SetDepartment(date(in.From), in.DepartmentId)
	}, func(acc store.Access, before, after organization.Employment) bool {
		return acc.Covers(manageEmployment, before, date(in.From)) && acc.Covers(manageEmployment, after, date(in.From))
	})
}

func (a API) SetEmploymentFte(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetEmploymentFteParams) {
	var in api.FteChange
	a.updateEmployment(w, r, id, params.IfMatch, &in, func(e *organization.Employment) error {
		f, err := fte(in.Fte)
		if err != nil {
			return err
		}
		return e.SetFte(date(in.From), f)
	}, sameDay(func() organization.Date { return date(in.From) }))
}

func (a API) SetEmploymentFullTimeNorm(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetEmploymentFullTimeNormParams) {
	var in api.FullTimeNormChange
	a.updateEmployment(w, r, id, params.IfMatch, &in, func(e *organization.Employment) error {
		norm, err := organization.NewNorm(in.DailyMinutes, in.WeeklyMinutes)
		if err != nil {
			return err
		}
		return e.SetNorm(date(in.From), norm)
	}, sameDay(func() organization.Date { return date(in.From) }))
}

func (a API) SetEmploymentAdditionalHoursThreshold(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetEmploymentAdditionalHoursThresholdParams) {
	var in api.ThresholdChange
	a.updateEmployment(w, r, id, params.IfMatch, &in, func(e *organization.Employment) error {
		return e.SetThreshold(date(in.From), organization.OptOf(in.Minutes))
	}, sameDay(func() organization.Date { return date(in.From) }))
}

func toDepartment(d organization.Department) api.Department {
	out := api.Department{
		Id: d.ID, Name: d.Name, StartDate: apiDate(d.Start), Version: d.Version,
		Parent:   make([]api.ParentEntry, 0, len(d.Axes.Parent)),
		TimeZone: make([]api.TimeZoneEntry, 0, len(d.Axes.TimeZone)),
	}
	for _, p := range d.Axes.Parent {
		out.Parent = append(out.Parent, api.ParentEntry{From: apiDate(p.From), ParentId: p.Value.Ptr()})
	}
	for _, t := range d.Axes.TimeZone {
		out.TimeZone = append(out.TimeZone, api.TimeZoneEntry{From: apiDate(t.From), TimeZone: t.Value.Ptr()})
	}
	return out
}

func (a API) CreateDepartment(w http.ResponseWriter, r *http.Request) {
	if err := a.organizationWide(r, "department.manage"); err != nil {
		fail(w, r, err)
		return
	}
	var in api.DepartmentCreate
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	d, err := a.store.CreateDepartment(r.Context(), in.Name, date(in.StartDate), organization.OptOf(in.ParentId), organization.OptOf(in.TimeZone))
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, d.Version, toDepartment(d))
}

func (a API) GetDepartment(w http.ResponseWriter, r *http.Request, id api.Id) {
	d, err := a.store.GetDepartment(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, d.Version, toDepartment(d))
}

func (a API) ListDepartments(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.ListDepartments(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	out := make([]api.Department, 0, len(list))
	for _, d := range list {
		out = append(out, toDepartment(d))
	}
	reply(w, http.StatusOK, 0, out)
}

func (a API) updateDepartment(w http.ResponseWriter, r *http.Request, id api.Id, header *string, body any, change func(*organization.Department) error) {
	if err := a.organizationWide(r, "department.manage"); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(header)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := decode(r, body); err != nil {
		fail(w, r, err)
		return
	}
	d, err := a.store.UpdateDepartment(r.Context(), id, version, change)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, d.Version, toDepartment(d))
}

func (a API) SetDepartmentName(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetDepartmentNameParams) {
	var in api.NameChange
	a.updateDepartment(w, r, id, params.IfMatch, &in, func(d *organization.Department) error {
		return d.SetName(strings.TrimSpace(in.Name))
	})
}

func (a API) SetDepartmentParent(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetDepartmentParentParams) {
	var in api.ParentChange
	a.updateDepartment(w, r, id, params.IfMatch, &in, func(d *organization.Department) error {
		return d.SetParent(date(in.From), organization.OptOf(in.ParentId))
	})
}

func (a API) SetDepartmentTimeZone(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetDepartmentTimeZoneParams) {
	var in api.TimeZoneChange
	a.updateDepartment(w, r, id, params.IfMatch, &in, func(d *organization.Department) error {
		return d.SetTimeZone(date(in.From), organization.OptOf(in.TimeZone))
	})
}

func toRole(r organization.Role) api.Role {
	return api.Role{Id: r.ID, Name: r.Name, Permissions: r.Permissions, Version: r.Version}
}

func (a API) CreateRole(w http.ResponseWriter, r *http.Request) {
	if err := a.organizationWide(r, "role.manage"); err != nil {
		fail(w, r, err)
		return
	}
	var in api.RoleInput
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	if err := a.roleChange(r, nil, in.Permissions); err != nil {
		fail(w, r, err)
		return
	}
	role, err := a.store.CreateRole(r.Context(), in.Name, in.Permissions)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, role.Version, toRole(role))
}

func (a API) GetRole(w http.ResponseWriter, r *http.Request, id api.Id) {
	role, err := a.store.GetRole(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, role.Version, toRole(role))
}

func (a API) UpdateRole(w http.ResponseWriter, r *http.Request, id api.Id, params api.UpdateRoleParams) {
	if err := a.organizationWide(r, "role.manage"); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	var in api.RoleInput
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	if err := a.roleChange(r, &id, in.Permissions); err != nil {
		fail(w, r, err)
		return
	}
	confirmed, err := a.roleOperation(r, id, in.Permissions)
	if err != nil {
		fail(w, r, err)
		return
	}
	role, err := a.store.UpdateRole(confirmed.Context(), id, version, in.Name, in.Permissions)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, role.Version, toRole(role))
}

func (a API) DeleteRole(w http.ResponseWriter, r *http.Request, id api.Id, params api.DeleteRoleParams) {
	if err := a.organizationWide(r, "role.manage"); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.store.DeleteRole(r.Context(), id, version); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a API) ListRoles(w http.ResponseWriter, r *http.Request, params api.ListRolesParams) {
	pg, err := page(params.Limit, params.Cursor)
	if err != nil {
		fail(w, r, err)
		return
	}
	list, cursor, err := a.store.ListRoles(r.Context(), pg)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.RolePage{Items: make([]api.Role, 0, len(list)), NextCursor: nextCursor(cursor)}
	for _, role := range list {
		out.Items = append(out.Items, toRole(role))
	}
	reply(w, http.StatusOK, 0, out)
}

func scope(in api.Scope) (organization.Scope, error) {
	var departments []organization.DepartmentScope
	if in.Departments != nil {
		for _, d := range *in.Departments {
			departments = append(departments, organization.DepartmentScope{DepartmentID: d.DepartmentId, IncludeSubtree: d.IncludeSubtree})
		}
	}
	return organization.NewScope(organization.ScopeKind(in.Kind), departments)
}

func toRoleAssignment(ra organization.RoleAssignment) api.RoleAssignment {
	s := api.Scope{Kind: api.ScopeKind(ra.Scope.Kind)}
	if ra.Scope.Kind == organization.ScopeDepartments {
		departments := make([]api.DepartmentScope, 0, len(ra.Scope.Departments))
		for _, d := range ra.Scope.Departments {
			departments = append(departments, api.DepartmentScope{DepartmentId: d.DepartmentID, IncludeSubtree: d.IncludeSubtree})
		}
		s.Departments = &departments
	}
	return api.RoleAssignment{Id: ra.ID, EmploymentId: ra.EmploymentID, RoleId: ra.RoleID, Scope: s, Version: ra.Version}
}

func (a API) CreateRoleAssignment(w http.ResponseWriter, r *http.Request) {
	if err := a.organizationWide(r, "role_assignment.manage"); err != nil {
		fail(w, r, err)
		return
	}
	var in api.RoleAssignmentCreate
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	var s *organization.Scope
	if in.Scope != nil {
		v, err := scope(*in.Scope)
		if err != nil {
			fail(w, r, err)
			return
		}
		s = &v
	}
	if err := a.grantable(r, in.EmploymentId, in.RoleId, s); err != nil {
		fail(w, r, err)
		return
	}
	confirmed, err := a.assignmentOperation(r, in.RoleId, s)
	if err != nil {
		fail(w, r, err)
		return
	}
	ra, err := a.store.CreateRoleAssignment(confirmed.Context(), in.EmploymentId, in.RoleId, s) //nolint:contextcheck
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, ra.Version, toRoleAssignment(ra))
}

func (a API) GetRoleAssignment(w http.ResponseWriter, r *http.Request, id api.Id) {
	ra, err := a.store.GetRoleAssignment(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.ownOrManage(r, ra.EmploymentID); err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, ra.Version, toRoleAssignment(ra))
}

func (a API) SetRoleAssignmentScope(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetRoleAssignmentScopeParams) {
	if err := a.organizationWide(r, "role_assignment.manage"); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	var in api.Scope
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	s, err := scope(in)
	if err != nil {
		fail(w, r, err)
		return
	}
	current, err := a.store.GetRoleAssignment(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.grantable(r, current.EmploymentID, current.RoleID, &s); err != nil {
		fail(w, r, err)
		return
	}
	confirmed, err := a.scopeOperation(r, current, s)
	if err != nil {
		fail(w, r, err)
		return
	}
	ra, err := a.store.SetRoleAssignmentScope(confirmed.Context(), id, version, s) //nolint:contextcheck
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, ra.Version, toRoleAssignment(ra))
}

func (a API) DeleteRoleAssignment(w http.ResponseWriter, r *http.Request, id api.Id, params api.DeleteRoleAssignmentParams) {
	if err := a.organizationWide(r, "role_assignment.manage"); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	current, err := a.store.GetRoleAssignment(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	if _, _, err := a.notOwn(r, current.EmploymentID); err != nil {
		fail(w, r, err)
		return
	}
	confirmed, err := a.removalOperation(r, current)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.store.DeleteRoleAssignment(confirmed.Context(), id, version); err != nil { //nolint:contextcheck
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a API) ListRoleAssignments(w http.ResponseWriter, r *http.Request, params api.ListRoleAssignmentsParams) {
	pg, err := page(params.Limit, params.Cursor)
	if err != nil {
		fail(w, r, err)
		return
	}
	if params.EmploymentId != nil {
		err = a.ownOrManage(r, *params.EmploymentId)
	} else {
		err = a.organizationWide(r, "role_assignment.manage")
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	list, cursor, err := a.store.ListRoleAssignments(r.Context(), store.RoleAssignmentFilter{
		EmploymentID: params.EmploymentId, RoleID: params.RoleId,
	}, pg)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.RoleAssignmentPage{Items: make([]api.RoleAssignment, 0, len(list)), NextCursor: nextCursor(cursor)}
	for _, ra := range list {
		out.Items = append(out.Items, toRoleAssignment(ra))
	}
	reply(w, http.StatusOK, 0, out)
}

func toHolidays(h organization.Holidays) api.Holidays {
	out := api.Holidays{Year: h.Year, Version: h.Version, Days: make([]api.Holiday, 0, len(h.Days))}
	for _, d := range h.Days {
		out.Days = append(out.Days, api.Holiday{Date: apiDate(d.Date), Name: d.Name, Source: new(api.HolidaySource(d.Source))})
	}
	return out
}

func (a API) GetHolidays(w http.ResponseWriter, r *http.Request, year int) {
	h, err := a.store.GetHolidays(r.Context(), year)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, h.Version, toHolidays(h))
}

func (a API) SetHolidays(w http.ResponseWriter, r *http.Request, year int, params api.SetHolidaysParams) {
	acc, err := a.access(r)
	if err == nil {
		err = allow(acc.Organization("holidays.configure"))
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	var in api.HolidaysInput
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	days := make([]organization.Holiday, 0, len(in.Days))
	for _, d := range in.Days {
		days = append(days, organization.Holiday{Date: date(d.Date), Name: strings.TrimSpace(d.Name)})
	}
	h, err := a.store.SetHolidays(r.Context(), year, version, days, acc.Organization("holiday.edit_past"))
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, h.Version, toHolidays(h))
}

func (a API) RequestPersonAccount(w http.ResponseWriter, r *http.Request, id api.Id, params api.RequestPersonAccountParams) {
	if err := a.person(r, id, false, "person.manage"); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	var in api.AccountRequest
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	p, err := a.store.RequestAccount(sensitive(r, api.AccessOperationAccountRequest).Context(), id, version, in.Login, organization.OptOf(in.Email))
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, p.Version, toPerson(p))
}

func (a API) RequestAccounts(w http.ResponseWriter, r *http.Request) {
	if err := a.organizationWide(r, "person.manage"); err != nil {
		fail(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, organization.ImportMaxBytes)
	var in api.AccountsRequest
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	if len(in.Accounts) == 0 || len(in.Accounts) > organization.ImportMaxRows {
		fail(w, r, &organization.InvalidError{Reason: fmt.Sprintf("accounts takes 1 to %d items", organization.ImportMaxRows)})
		return
	}
	requests := make([]store.AccountRequest, 0, len(in.Accounts))
	for _, x := range in.Accounts {
		requests = append(requests, store.AccountRequest{PersonID: x.PersonId, Login: x.Login, Email: organization.OptOf(x.Email)})
	}
	requested, err := a.store.RequestAccounts(sensitive(r, api.AccessOperationAccountsRequest).Context(), requests) //nolint:contextcheck
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, 0, api.AccountsRequested{Requested: requested})
}

func (a API) BlockPersonAccount(w http.ResponseWriter, r *http.Request, id api.Id) {
	a.setAccountBlocked(w, r, id, true)
}

func (a API) UnblockPersonAccount(w http.ResponseWriter, r *http.Request, id api.Id) {
	a.setAccountBlocked(w, r, id, false)
}

func (a API) setAccountBlocked(w http.ResponseWriter, r *http.Request, id uuid.UUID, blocked bool) {
	if err := a.person(r, id, false, "person.manage"); err != nil {
		fail(w, r, err)
		return
	}
	confirmed, err := a.blockOperation(r, id, blocked)
	if err != nil {
		fail(w, r, err)
		return
	}
	p, err := a.store.SetAccountBlocked(confirmed.Context(), id, blocked)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, p.Version, toPerson(p))
}

func (a API) SetPersonAccountEmail(w http.ResponseWriter, r *http.Request, id api.Id) {
	if err := a.person(r, id, false, "person.manage"); err != nil {
		fail(w, r, err)
		return
	}
	if err := a.coversAdministrator(r, id); err != nil {
		fail(w, r, err)
		return
	}
	var in api.AccountEmail
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	p, err := a.store.SetAccountEmail(sensitive(r, api.AccessOperationAccountEmail).Context(), id, organization.OptOf(in.Email)) //nolint:contextcheck
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, p.Version, toPerson(p))
}

func (a API) ResetPersonLogin(w http.ResponseWriter, r *http.Request, id api.Id) {
	if err := a.person(r, id, false, "person.manage"); err != nil {
		fail(w, r, err)
		return
	}
	confirmed, err := a.resetOperation(r, id)
	if err != nil {
		fail(w, r, err)
		return
	}
	p, err := a.store.ResetLogin(confirmed.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, p.Version, toPerson(p))
}

func (a API) DeletePerson(w http.ResponseWriter, r *http.Request, id api.Id, params api.DeletePersonParams) {
	if err := a.organizationWide(r, "person.delete"); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.store.DeletePerson(r.Context(), id, version); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a API) ListPersonsDueForDeletion(w http.ResponseWriter, r *http.Request, params api.ListPersonsDueForDeletionParams) {
	if err := a.organizationWide(r, "person.delete"); err != nil {
		fail(w, r, err)
		return
	}
	pg, err := page(params.Limit, params.Cursor)
	if err != nil {
		fail(w, r, err)
		return
	}
	persons, cursor, err := a.store.DuePersons(r.Context(), pg)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.PersonPage{Items: make([]api.Person, 0, len(persons)), NextCursor: nextCursor(cursor)}
	for _, p := range persons {
		out.Items = append(out.Items, toPerson(p))
	}
	reply(w, http.StatusOK, 0, out)
}

func (a API) IssueActivationCode(w http.ResponseWriter, r *http.Request, id api.Id) {
	if err := a.person(r, id, false, "person.manage"); err != nil {
		fail(w, r, err)
		return
	}
	if err := a.coversAdministrator(r, id); err != nil {
		fail(w, r, err)
		return
	}
	code, err := a.store.ActivationCode(sensitive(r, api.AccessOperationActivationCode).Context(), id, a.pairing.Provider)
	if err != nil {
		fail(w, r, err)
		return
	}
	png, err := qrPNG(code.URL)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, 0, api.ActivationCode{Code: code.Code, Url: code.URL, ExpiresAt: code.ExpiresAt, Qr: png})
}

func (a API) GetMe(w http.ResponseWriter, r *http.Request) {
	acc, err := a.access(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	me, err := a.store.Me(r.Context(), acc)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, 0, api.Me{
		PersonId: me.Person.ID, FirstName: me.Person.FirstName, LastName: me.Person.LastName,
		Login: me.Person.Login.Ptr(), Permissions: me.Permissions,
	})
}

func (a API) GetDepartmentAccess(w http.ResponseWriter, r *http.Request, id api.Id, params api.GetDepartmentAccessParams) {
	acc, err := a.access(r)
	if err == nil {
		err = allow(acc.Organization("role_assignment.manage"))
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	day := acc.Today()
	if params.On != nil {
		day = date(*params.On)
	}
	permission := ""
	if params.Permission != nil {
		permission = *params.Permission
	}
	list, err := a.store.DepartmentAccess(r.Context(), id, day, permission)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := make([]api.DepartmentAccess, 0, len(list))
	for _, x := range list {
		out = append(out, api.DepartmentAccess{
			AssignmentId: x.AssignmentID, EmploymentId: x.EmploymentID, PersonId: x.PersonID, RoleId: x.RoleID,
			Permissions: x.Permissions, Via: api.DepartmentAccessVia(x.Via), ViaDepartmentId: x.ViaDepartmentID,
		})
	}
	reply(w, http.StatusOK, 0, out)
}

func (a API) ListAssignmentAudit(w http.ResponseWriter, r *http.Request, params api.ListAssignmentAuditParams) {
	if err := a.organizationWide(r, "role_assignment.manage"); err != nil {
		fail(w, r, err)
		return
	}
	pg, err := page(params.Limit, params.Cursor)
	if err != nil {
		fail(w, r, err)
		return
	}
	list, cursor, err := a.store.ListAudit(r.Context(), params.PersonId, pg)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.AuditPage{Items: make([]api.AuditEntry, 0, len(list)), NextCursor: nextCursor(cursor)}
	for _, e := range list {
		before, err := object(e.Before)
		if err == nil {
			var after *map[string]any
			after, err = object(e.After)
			out.Items = append(out.Items, api.AuditEntry{
				Id: e.ID, At: e.At, ActorPersonId: e.ActorPersonID, ApproverPersonId: e.ApproverID, Kind: api.AuditEntryKind(e.Kind), TargetId: e.TargetID,
				SubjectPersonId: e.SubjectPersonID, Before: before, After: after,
			})
		}
		if err != nil {
			fail(w, r, fmt.Errorf("decode audit %s: %w", e.ID, err))
			return
		}
	}
	reply(w, http.StatusOK, 0, out)
}
