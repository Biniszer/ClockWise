package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"go.opentelemetry.io/otel/trace"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/schedules/gen/api"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
	"github.com/Biniszer/clockwise/services/schedules/internal/store"
)

type API struct {
	store *store.Store
	hub   *push.Hub
}

var _ api.ServerInterface = API{}

func traceID(r *http.Request) string {
	return trace.SpanContextFromContext(r.Context()).TraceID().String()
}

func problem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	p := api.Problem{Type: "about:blank", Title: http.StatusText(status), Status: status, Code: code, TraceId: traceID(r)}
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
	var day *store.DayError
	var collision *store.CollisionError
	var warnings *store.WarningsError
	var swap *store.SwapBlockedError
	switch {
	case errors.As(err, &day):
		problem(w, r, http.StatusBadRequest, day.Err.Code, fmt.Sprintf("[%d]: %s", day.Index, day.Err.Detail))
	case errors.Is(err, store.ErrRange):
		problem(w, r, http.StatusBadRequest, "invalid_range", err.Error())
	case errors.Is(err, store.ErrForbidden):
		problem(w, r, http.StatusForbidden, "forbidden", "")
	case errors.Is(err, store.ErrPastDay):
		problem(w, r, http.StatusForbidden, "past_day", "")
	case errors.Is(err, store.ErrUnknownEmployment):
		problem(w, r, http.StatusNotFound, "unknown_employment", err.Error())
	case errors.Is(err, store.ErrUnknownDepartment):
		problem(w, r, http.StatusNotFound, "unknown_department", err.Error())
	case errors.As(err, &collision):
		publicationProblem(w, r, http.StatusConflict, "collision", collision.Warnings)
	case errors.As(err, &warnings):
		publicationProblem(w, r, http.StatusUnprocessableEntity, "warnings_not_accepted", warnings.Warnings)
	case errors.As(err, &swap):
		problem(w, r, http.StatusUnprocessableEntity, swap.Code, "")
	case errors.Is(err, store.ErrStale):
		problem(w, r, http.StatusConflict, "stale", "")
	case errors.Is(err, store.ErrInvalidState):
		problem(w, r, http.StatusConflict, "invalid_state", "")
	case errors.Is(err, store.ErrDayPublished):
		problem(w, r, http.StatusConflict, "day_published", "")
	case errors.Is(err, store.ErrReasonRequired):
		problem(w, r, http.StatusBadRequest, "reason_required", "")
	case errors.Is(err, store.ErrUnknownTemplate):
		problem(w, r, http.StatusNotFound, "unknown_template", "")
	case errors.Is(err, store.ErrUnknownSwap):
		problem(w, r, http.StatusNotFound, "unknown_swap", "")
	default:
		slog.ErrorContext(r.Context(), "request failed", "error", err)
		problem(w, r, http.StatusInternalServerError, "internal", "")
	}
}

func publicationProblem(w http.ResponseWriter, r *http.Request, status int, code string, ws []schedules.Warning) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.PublicationProblem{
		Type: "about:blank", Title: http.StatusText(status), Status: status, Code: code, TraceId: traceID(r), Warnings: warningsOut(ws),
	})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func actor(r *http.Request) uuid.UUID {
	id, _ := auth.Person(r.Context())
	return id
}

func date(t time.Time) openapi_types.Date { return openapi_types.Date{Time: t} }

func warningsOut(ws []schedules.Warning) []api.Warning {
	out := make([]api.Warning, 0, len(ws))
	for _, w := range ws {
		d := api.WarningDetail{From: w.From, To: w.To, OtherEmploymentId: w.Other, RestMinutes: w.RestMinutes, LongestRestMinutes: w.LongestRestMinutes,
			PlannedMinutes: w.PlannedMinutes, NormMinutes: w.NormMinutes}
		if w.PeriodTo != nil {
			t := date(*w.PeriodTo)
			d.PeriodTo = &t
		}
		if w.Week != nil {
			week := date(*w.Week)
			d.Week = &week
		}
		out = append(out, api.Warning{Kind: api.WarningKind(w.Kind), EmploymentId: w.Employment, Date: date(w.Date), Detail: d})
	}
	return out
}

func shiftsOut(ss []schedules.Shift) []api.Shift {
	out := make([]api.Shift, 0, len(ss))
	for _, s := range ss {
		out = append(out, api.Shift{Start: s.Start, End: s.End, BreakMinutes: s.BreakMinutes})
	}
	return out
}

func dayIn(d api.Day) schedules.Day {
	out := schedules.Day{DayType: schedules.DayType(d.DayType), Shifts: make([]schedules.Shift, 0, len(d.Shifts))}
	for _, s := range d.Shifts {
		out.Shifts = append(out.Shifts, schedules.Shift{Start: s.Start, End: s.End, BreakMinutes: s.BreakMinutes})
	}
	return out
}

func (a API) GetDepartmentSchedule(w http.ResponseWriter, r *http.Request, department api.DepartmentId, params api.GetDepartmentScheduleParams) {
	g, err := a.store.DepartmentSchedule(r.Context(), actor(r), department, params.From.Time, params.To.Time)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.DepartmentSchedule{Employments: []api.GridEmployment{}, Months: []api.MonthState{}}
	for _, e := range g.Employments {
		ge := api.GridEmployment{EmploymentId: e.Employment, PersonId: e.Person, FirstName: e.FirstName, LastName: e.LastName, Days: []api.GridDay{},
			Summary: api.Summary{PlannedMinutes: e.Planned, NormMinutes: e.Norm, Warnings: e.Warnings}}
		for _, d := range e.Days {
			gd := api.GridDay{Date: date(d.Date), Warnings: warningsOut(d.Warnings), Absences: absencesOut(d.Absences), Unavailable: availabilityOut(d.Unavailable)}
			if d.Published != nil {
				gd.Published = &api.PublishedDay{DayType: api.DayType(d.Published.DayType), Shifts: shiftsOut(d.Published.Shifts), Changed: d.Published.Changed}
			}
			if d.Draft != nil {
				gd.Draft = &api.Day{DayType: api.DayType(d.Draft.DayType), Shifts: shiftsOut(d.Draft.Shifts)}
			}
			ge.Days = append(ge.Days, gd)
		}
		out.Employments = append(out.Employments, ge)
	}
	for _, m := range g.Months {
		out.Months = append(out.Months, api.MonthState{Month: date(m.Month), State: api.MonthStateState(m.State)})
	}
	reply(w, http.StatusOK, out)
}

func (a API) SaveDrafts(w http.ResponseWriter, r *http.Request) {
	var body api.DraftDays
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badRequest(w, r, err)
		return
	}
	if len(body.Days) == 0 || len(body.Days) > 2000 {
		badRequest(w, r, errors.New("days: 1..2000 entries"))
		return
	}
	inputs := make([]store.DraftInput, 0, len(body.Days))
	for _, d := range body.Days {
		inputs = append(inputs, store.DraftInput{Employment: d.EmploymentId, Date: d.Date.Time, Day: dayIn(d.Day)})
	}
	ws, err := a.store.SaveDrafts(r.Context(), actor(r), inputs)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, api.Warnings{Warnings: warningsOut(ws)})
}

func (a API) DiscardDrafts(w http.ResponseWriter, r *http.Request) {
	var body api.DraftKeys
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badRequest(w, r, err)
		return
	}
	if len(body.Days) == 0 || len(body.Days) > 2000 {
		badRequest(w, r, errors.New("days: 1..2000 entries"))
		return
	}
	keys := make([]schedules.Key, 0, len(body.Days))
	for _, d := range body.Days {
		keys = append(keys, schedules.Key{Employment: d.EmploymentId, Date: d.Date.Time})
	}
	if err := a.store.DiscardDrafts(r.Context(), actor(r), keys); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a API) Publish(w http.ResponseWriter, r *http.Request, department api.DepartmentId) {
	var body api.PublicationRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badRequest(w, r, err)
		return
	}
	published, err := a.store.Publish(r.Context(), actor(r), department, body.From.Time, body.To.Time, body.AcceptWarnings)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Publication{Published: []api.PublishedMonth{}}
	for _, p := range published {
		out.Published = append(out.Published, api.PublishedMonth{EmploymentId: p.Employment, Month: date(p.Month), Version: p.Version})
	}
	reply(w, http.StatusOK, out)
}

func (a API) GetPersonSchedule(w http.ResponseWriter, r *http.Request, person openapi_types.UUID, params api.GetPersonScheduleParams) {
	view, err := a.store.PersonSchedule(r.Context(), actor(r), person, params.From.Time, params.To.Time)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.PersonSchedule{Employments: []api.PersonEmployment{}, Availability: []api.Availability{}, Swaps: []api.Swap{}}
	for _, u := range view.Availability {
		out.Availability = append(out.Availability, *availabilityOut(&u))
	}
	for _, s := range view.Swaps {
		out.Swaps = append(out.Swaps, swapOut(s))
	}
	for _, e := range view.Employments {
		pe := api.PersonEmployment{EmploymentId: e.Employment, Days: []api.PersonDay{}}
		for _, d := range e.Days {
			pe.Days = append(pe.Days, api.PersonDay{Date: date(d.Date), DayType: api.DayType(d.Day.DayType), Shifts: shiftsOut(d.Day.Shifts), Changed: d.Day.Changed})
		}
		out.Employments = append(out.Employments, pe)
	}
	reply(w, http.StatusOK, out)
}

func jsonDecode(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }
