package http

import (
	"errors"
	"net/http"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/Biniszer/clockwise/services/schedules/gen/api"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
	"github.com/Biniszer/clockwise/services/schedules/internal/store"
)

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := jsonDecode(r, v); err != nil {
		badRequest(w, r, err)
		return false
	}
	return true
}

func absencesOut(as []schedules.AbsenceCopy) []api.DayAbsence {
	out := make([]api.DayAbsence, 0, len(as))
	for _, a := range as {
		out = append(out, api.DayAbsence{Id: a.ID, TypeId: a.Type, Behaviour: a.Behaviour, State: api.DayAbsenceState(a.State), StartsAt: a.StartsAt, EndsAt: a.EndsAt})
	}
	return out
}

func availabilityOut(u *schedules.Unavailability) *api.Availability {
	if u == nil {
		return nil
	}
	return &api.Availability{Date: date(u.Date), StartTime: u.Start, EndTime: u.End, Note: u.Note}
}

func swapOut(s store.Swap) api.Swap {
	sw := s.Row
	out := api.Swap{Id: sw.ID, Kind: api.SwapKind(sw.Kind), RequesterEmploymentId: sw.RequesterEmployment, RequesterPersonId: sw.RequesterPerson,
		RequesterDate: date(sw.RequesterDate), PartnerEmploymentId: sw.PartnerEmployment, PartnerPersonId: sw.PartnerPerson,
		State: api.SwapState(sw.State), Stale: s.Stale, Reason: sw.Reason, CreatedAt: sw.CreatedAt}
	if sw.PartnerDate != nil {
		d := date(*sw.PartnerDate)
		out.PartnerDate = &d
	}
	return out
}

func templateOut(t store.Template) api.Template {
	out := api.Template{Id: t.ID, Name: t.Name, Days: []api.Day{}}
	for _, d := range t.Days {
		out.Days = append(out.Days, api.Day{DayType: api.DayType(d.DayType), Shifts: shiftsOut(d.Shifts)})
	}
	return out
}

func templateIn(in api.TemplateInput) store.Template {
	t := store.Template{Name: in.Name}
	for _, d := range in.Days {
		t.Days = append(t.Days, dayIn(d))
	}
	return t
}

func (a API) ListTemplates(w http.ResponseWriter, r *http.Request) {
	ts, err := a.store.Templates(r.Context(), actor(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Templates{Templates: []api.Template{}}
	for _, t := range ts {
		out.Templates = append(out.Templates, templateOut(t))
	}
	reply(w, http.StatusOK, out)
}

func (a API) CreateTemplate(w http.ResponseWriter, r *http.Request) {
	var in api.TemplateInput
	if !decode(w, r, &in) {
		return
	}
	t, err := a.store.SaveTemplate(r.Context(), actor(r), templateIn(in), true)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, templateOut(t))
}

func (a API) UpdateTemplate(w http.ResponseWriter, r *http.Request, id api.TemplateId) {
	var in api.TemplateInput
	if !decode(w, r, &in) {
		return
	}
	t := templateIn(in)
	t.ID = id
	t, err := a.store.SaveTemplate(r.Context(), actor(r), t, false)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, templateOut(t))
}

func (a API) DeleteTemplate(w http.ResponseWriter, r *http.Request, id api.TemplateId) {
	if err := a.store.DeleteTemplate(r.Context(), actor(r), id); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a API) ApplyTemplate(w http.ResponseWriter, r *http.Request, id api.TemplateId) {
	var in api.TemplateApplication
	if !decode(w, r, &in) {
		return
	}
	offsets := make([]store.Offset, 0, len(in.Employments))
	for _, e := range in.Employments {
		offsets = append(offsets, store.Offset{Employment: e.EmploymentId, Offset: e.Offset})
	}
	ws, err := a.store.ApplyTemplate(r.Context(), actor(r), id, in.From.Time, in.To.Time, in.CycleStart.Time, offsets)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, api.Warnings{Warnings: warningsOut(ws)})
}

func (a API) CopyPeriod(w http.ResponseWriter, r *http.Request) {
	var in api.PeriodCopy
	if !decode(w, r, &in) {
		return
	}
	var ids []openapi_types.UUID
	if in.EmploymentIds != nil {
		ids = *in.EmploymentIds
	}
	if (in.DepartmentId == nil) == (len(ids) == 0) {
		badRequest(w, r, errors.New("exactly one of employmentIds and departmentId"))
		return
	}
	ws, err := a.store.CopyPeriod(r.Context(), actor(r), ids, in.DepartmentId, in.SourceFrom.Time, in.SourceTo.Time, in.TargetFrom.Time)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, api.Warnings{Warnings: warningsOut(ws)})
}

func (a API) SetAvailability(w http.ResponseWriter, r *http.Request, day api.Date) {
	var in api.AvailabilityInput
	if !decode(w, r, &in) {
		return
	}
	if err := a.store.SetAvailability(r.Context(), actor(r), day.Time, in.StartTime, in.EndTime, in.Note); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a API) ClearAvailability(w http.ResponseWriter, r *http.Request, day api.Date) {
	if err := a.store.ClearAvailability(r.Context(), actor(r), day.Time); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func swapResult(w http.ResponseWriter, r *http.Request, status int, s store.Swap, ws []schedules.Warning, err error) {
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, status, api.SwapResult{Swap: swapOut(s), Warnings: warningsOut(ws)})
}

func (a API) RequestSwap(w http.ResponseWriter, r *http.Request) {
	var in api.SwapRequest
	if !decode(w, r, &in) {
		return
	}
	s, ws, err := a.store.RequestSwap(r.Context(), actor(r), store.SwapInput{Kind: string(in.Kind), Requester: in.RequesterEmploymentId,
		Partner: in.PartnerEmploymentId, RequesterDate: in.RequesterDate.Time, PartnerDate: inDate(in.PartnerDate)})
	swapResult(w, r, http.StatusCreated, s, ws, err)
}

func (a API) SwapCandidates(w http.ResponseWriter, r *http.Request, params api.SwapCandidatesParams) {
	cs, err := a.store.SwapCandidates(r.Context(), actor(r), params.EmploymentId, params.Date.Time)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Candidates{Candidates: []api.Candidate{}}
	for _, c := range cs {
		out.Candidates = append(out.Candidates, api.Candidate{EmploymentId: c.Employment, PersonId: c.Person, FirstName: c.FirstName, LastName: c.LastName})
	}
	reply(w, http.StatusOK, out)
}

func (a API) PendingSwaps(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.PendingSwaps(r.Context(), actor(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Swaps{Swaps: []api.SwapResult{}}
	for _, it := range items {
		out.Swaps = append(out.Swaps, api.SwapResult{Swap: swapOut(it.Swap), Warnings: warningsOut(it.Warnings)})
	}
	reply(w, http.StatusOK, out)
}

func (a API) AnswerSwap(w http.ResponseWriter, r *http.Request, id api.SwapId) {
	var in api.Answer
	if !decode(w, r, &in) {
		return
	}
	s, ws, err := a.store.AnswerSwap(r.Context(), actor(r), id, in.Accept)
	swapResult(w, r, http.StatusOK, s, ws, err)
}

func (a API) DecideSwap(w http.ResponseWriter, r *http.Request, id api.SwapId) {
	var in api.SwapDecision
	if !decode(w, r, &in) {
		return
	}
	s, ws, err := a.store.DecideSwap(r.Context(), actor(r), id, in.Approve, in.Reason)
	swapResult(w, r, http.StatusOK, s, ws, err)
}

func (a API) WithdrawSwap(w http.ResponseWriter, r *http.Request, id api.SwapId) {
	s, err := a.store.WithdrawSwap(r.Context(), actor(r), id)
	swapResult(w, r, http.StatusOK, s, nil, err)
}

func inDate(d *openapi_types.Date) *time.Time {
	if d == nil {
		return nil
	}
	t := d.Time
	return &t
}
