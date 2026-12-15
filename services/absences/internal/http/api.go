package http

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"go.opentelemetry.io/otel/trace"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/absences/gen/api"
	"github.com/Biniszer/clockwise/services/absences/internal/absences"
	"github.com/Biniszer/clockwise/services/absences/internal/store"
)

type API struct {
	store *store.Store
	hub   *push.Hub
}

var _ api.ServerInterface = API{}

func problem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	p := api.Problem{Type: "about:blank", Title: http.StatusText(status), Status: status, Code: code,
		TraceId: trace.SpanContextFromContext(r.Context()).TraceID().String()}
	if detail != "" {
		p.Detail = &detail
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func badRequest(w http.ResponseWriter, r *http.Request, err error) {
	problem(w, r, http.StatusBadRequest, "validation", err.Error())
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	var invalid *absences.InvalidError
	var blocked *store.BlockedError
	switch {
	case errors.As(err, &invalid):
		problem(w, r, http.StatusBadRequest, invalid.Code, invalid.Detail)
	case errors.As(err, &blocked):
		problem(w, r, http.StatusUnprocessableEntity, blocked.Code, "")
	case errors.Is(err, store.ErrReasonRequired):
		problem(w, r, http.StatusBadRequest, "reason_required", "")
	case errors.Is(err, store.ErrForbidden):
		problem(w, r, http.StatusForbidden, "forbidden", "")
	case errors.Is(err, store.ErrOwnRequest):
		problem(w, r, http.StatusForbidden, "own_request", "")
	case errors.Is(err, store.ErrNotForEmployees):
		problem(w, r, http.StatusForbidden, "type_not_for_employees", "")
	case errors.Is(err, store.ErrUnknownEmployment):
		problem(w, r, http.StatusNotFound, "unknown_employment", err.Error())
	case errors.Is(err, store.ErrUnknownDepartment):
		problem(w, r, http.StatusNotFound, "unknown_department", err.Error())
	case errors.Is(err, store.ErrUnknownType):
		problem(w, r, http.StatusNotFound, "unknown_absence_type", err.Error())
	case errors.Is(err, store.ErrUnknownAbsence):
		problem(w, r, http.StatusNotFound, "unknown_absence", err.Error())
	case errors.Is(err, store.ErrInvalidState):
		problem(w, r, http.StatusConflict, "invalid_state", "")
	default:
		slog.ErrorContext(r.Context(), "request failed", "error", err)
		problem(w, r, http.StatusInternalServerError, "internal", "")
	}
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		badRequest(w, r, err)
		return false
	}
	return true
}

func actor(r *http.Request) uuid.UUID {
	id, _ := auth.Person(r.Context())
	return id
}

func date(t time.Time) openapi_types.Date { return openapi_types.Date{Time: t} }

func optDate(t *time.Time) *openapi_types.Date {
	if t == nil {
		return nil
	}
	d := date(*t)
	return &d
}

func inDate(d *openapi_types.Date) *time.Time {
	if d == nil {
		return nil
	}
	t := d.Time
	return &t
}

func inUnit(u *api.Unit) *absences.Unit {
	if u == nil {
		return nil
	}
	v := absences.Unit(*u)
	return &v
}

func absenceOut(v store.View) api.Absence {
	r := v.Row
	out := api.Absence{Id: r.ID, EmploymentId: r.EmploymentID, PersonId: r.PersonID, TypeId: r.TypeID, Behaviour: api.Behaviour(v.Behaviour),
		From: date(r.FromDate), To: date(r.ToDate), StartTime: r.StartTime, EndTime: r.EndTime, ForDate: optDate(r.ForDate), Note: r.Note,
		State: api.State(r.State), Reason: r.Reason, Minutes: v.Minutes, Days: v.Days, SubmittedAt: r.SubmittedAt, DecidedAt: r.DecidedAt}
	if r.Unit != nil {
		u := api.Unit(*r.Unit)
		out.Unit = &u
	}
	if r.Cancellation != nil {
		c := api.AbsenceCancellation(*r.Cancellation)
		out.Cancellation = &c
	}
	return out
}

func warningsOut(ws []absences.Warning) []api.Warning {
	out := make([]api.Warning, 0, len(ws))
	for _, w := range ws {
		out = append(out, api.Warning{Code: api.WarningCode(w.Code), Date: optDate(w.Date), Minutes: w.Minutes})
	}
	return out
}

func typeOut(t absences.Type) api.AbsenceType {
	p := api.LimitParams{Days: t.Params.Days, Hours: t.Params.Hours, MaxDays: t.Params.MaxDays, OnDemandDays: t.Params.OnDemandDays}
	if t.Params.Unit != nil {
		u := api.AnnualUnit(*t.Params.Unit)
		p.Unit = &u
	}
	return api.AbsenceType{Id: t.ID, Name: t.Name, Behaviour: api.Behaviour(t.Behaviour), EmployeeRequest: t.EmployeeRequest,
		Active: t.Active, LimitKind: api.LimitKind(t.Limit), LimitParams: p}
}

func typeIn(in api.AbsenceTypeInput) absences.Type {
	t := absences.Type{Name: in.Name, Behaviour: absences.Behaviour(in.Behaviour), EmployeeRequest: in.EmployeeRequest, Active: in.Active,
		Limit: absences.LimitKind(in.LimitKind), Params: absences.LimitParams{Days: in.LimitParams.Days, Hours: in.LimitParams.Hours,
			MaxDays: in.LimitParams.MaxDays, OnDemandDays: in.LimitParams.OnDemandDays}}
	if in.LimitParams.Unit != nil {
		u := absences.Unit(*in.LimitParams.Unit)
		t.Params.Unit = &u
	}
	return t
}

func (a API) ListAbsenceTypes(w http.ResponseWriter, r *http.Request) {
	types, err := a.store.Types(r.Context(), actor(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.AbsenceTypes{Types: []api.AbsenceType{}}
	for _, t := range types {
		out.Types = append(out.Types, typeOut(t))
	}
	reply(w, http.StatusOK, out)
}

func (a API) CreateAbsenceType(w http.ResponseWriter, r *http.Request) {
	var in api.AbsenceTypeInput
	if !decode(w, r, &in) {
		return
	}
	t, err := a.store.SaveType(r.Context(), actor(r), typeIn(in), true)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, typeOut(t))
}

func (a API) UpdateAbsenceType(w http.ResponseWriter, r *http.Request, id api.TypeId) {
	var in api.AbsenceTypeInput
	if !decode(w, r, &in) {
		return
	}
	t := typeIn(in)
	t.ID = id
	t, err := a.store.SaveType(r.Context(), actor(r), t, false)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, typeOut(t))
}

func (a API) SetEntitlement(w http.ResponseWriter, r *http.Request, employment openapi_types.UUID, year int) {
	var in api.Entitlement
	if !decode(w, r, &in) {
		return
	}
	ent := absences.Entitlement{Days: in.Days, CarriedOver: in.CarriedOverMinutes}
	if in.UsedOutsideMinutes != nil {
		ent.UsedOutside = *in.UsedOutsideMinutes
	}
	if in.OnDemandUsedOutside != nil {
		ent.OnDemandOutside = *in.OnDemandUsedOutside
	}
	if err := ent.Check(); err != nil {
		badRequest(w, r, err)
		return
	}
	if err := a.store.SetEntitlement(r.Context(), actor(r), employment, year, ent); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func request(in api.AbsenceRequest) store.Request {
	return store.Request{Employment: in.EmploymentId, Type: in.TypeId, From: in.From.Time, To: in.To.Time, Start: in.StartTime,
		End: in.EndTime, ForDate: inDate(in.ForDate), Unit: inUnit(in.Unit), Note: in.Note}
}

func (a API) PreviewAbsence(w http.ResponseWriter, r *http.Request) {
	var in api.AbsenceRequest
	if !decode(w, r, &in) {
		return
	}
	res, err := a.store.Preview(r.Context(), actor(r), request(in))
	if err != nil {
		fail(w, r, err)
		return
	}
	blocks := res.Blocks
	if blocks == nil {
		blocks = []string{}
	}
	reply(w, http.StatusOK, api.Preview{Minutes: res.Usage.Total(), Days: res.Usage.Days(), Warnings: warningsOut(res.Warnings), Blocks: blocks})
}

func (a API) RequestAbsence(w http.ResponseWriter, r *http.Request) {
	var in api.AbsenceRequest
	if !decode(w, r, &in) {
		return
	}
	v, ws, err := a.store.RequestAbsence(r.Context(), actor(r), request(in))
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, api.AbsenceResult{Absence: absenceOut(v), Warnings: warningsOut(ws)})
}

func (a API) EnterAbsences(w http.ResponseWriter, r *http.Request) {
	var in api.EntryRequest
	if !decode(w, r, &in) {
		return
	}
	if (in.DepartmentId == nil) == (in.EmploymentIds == nil || len(*in.EmploymentIds) == 0) {
		badRequest(w, r, errors.New("exactly one of employmentIds and departmentId"))
		return
	}
	en := store.Entry{Request: store.Request{Type: in.TypeId, From: in.From.Time, To: in.To.Time, Start: in.StartTime, End: in.EndTime,
		ForDate: inDate(in.ForDate), Unit: inUnit(in.Unit), Note: in.Note}, Department: in.DepartmentId}
	if in.EmploymentIds != nil {
		en.Employments = *in.EmploymentIds
	}
	views, ws, err := a.store.Enter(r.Context(), actor(r), en)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Entries{Absences: []api.Absence{}, Warnings: warningsOut(ws)}
	for _, v := range views {
		out.Absences = append(out.Absences, absenceOut(v))
	}
	reply(w, http.StatusCreated, out)
}

func (a API) WithdrawAbsence(w http.ResponseWriter, r *http.Request, id api.AbsenceId) {
	v, err := a.store.Withdraw(r.Context(), actor(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, absenceOut(v))
}

func (a API) RequestCancellation(w http.ResponseWriter, r *http.Request, id api.AbsenceId) {
	v, err := a.store.RequestCancellation(r.Context(), actor(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, absenceOut(v))
}

func (a API) DecideAbsence(w http.ResponseWriter, r *http.Request, id api.AbsenceId) {
	var in api.Decision
	if !decode(w, r, &in) {
		return
	}
	v, ws, err := a.store.Decide(r.Context(), actor(r), id, in.Approve, in.Reason)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, api.AbsenceResult{Absence: absenceOut(v), Warnings: warningsOut(ws)})
}

func (a API) CancelAbsence(w http.ResponseWriter, r *http.Request, id api.AbsenceId) {
	var in api.Reason
	if !decode(w, r, &in) {
		return
	}
	v, err := a.store.Cancel(r.Context(), actor(r), id, in.Reason)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, absenceOut(v))
}

func (a API) GetPersonAbsences(w http.ResponseWriter, r *http.Request, person openapi_types.UUID, params api.GetPersonAbsencesParams) {
	views, balances, err := a.store.PersonAbsences(r.Context(), actor(r), person, params.Year)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.PersonAbsences{Absences: []api.Absence{}, Balances: []api.Balance{}}
	for _, v := range views {
		out.Absences = append(out.Absences, absenceOut(v))
	}
	for _, b := range balances {
		ab := api.Balance{EmploymentId: b.Employment, Year: params.Year, Limits: []api.LimitBalance{}}
		if p := b.Pool; p != nil {
			ab.Pool = &api.PoolBalance{EntitledMinutes: p.Entitled, CarryOverMinutes: p.CarryOver, CarryOverDeadline: date(p.Deadline),
				UsedOutsideMinutes: p.UsedOutside, UsedMinutes: p.Used, RemainingMinutes: p.Remaining, EntitlementSet: p.Set}
		}
		for _, l := range b.Limits {
			lb := api.LimitBalance{TypeId: l.Type, Used: l.Used, Limit: l.Limit}
			if l.Unit != absences.DaysOrHours {
				u := api.Unit(l.Unit)
				lb.Unit = &u
			}
			ab.Limits = append(ab.Limits, lb)
		}
		ab.TimeBank = api.TimeBank{BalanceMinutes: b.TimeBank.Minutes, PlannedMinutes: b.TimeBank.Planned, AsOf: optDate(b.TimeBank.AsOf)}
		out.Balances = append(out.Balances, ab)
	}
	reply(w, http.StatusOK, out)
}

func (a API) ListPending(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.Pending(r.Context(), actor(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Pending{Items: []api.PendingItem{}}
	for _, it := range items {
		kind := api.PendingItemKind("request")
		if it.Cancellation {
			kind = "cancellation"
		}
		out.Items = append(out.Items, api.PendingItem{Absence: absenceOut(it.View), Kind: kind, FirstName: it.FirstName, LastName: it.LastName,
			Warnings: warningsOut(it.Warnings)})
	}
	reply(w, http.StatusOK, out)
}
