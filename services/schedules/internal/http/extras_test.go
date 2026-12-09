package http

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Biniszer/clockwise/services/schedules/gen/api"
	absv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/absences/v1"
	orgv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/organization/v1"
	wtv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/worktime/v1"
	"github.com/Biniszer/clockwise/services/schedules/internal/store"
)

var cycle = map[string]any{"name": "4 brygady", "days": []any{
	map[string]any{"dayType": "work", "shifts": []shift{{"06:00", "18:00", nil}}},
	map[string]any{"dayType": "work", "shifts": []shift{{"18:00", "06:00", nil}}},
	map[string]any{"dayType": "day_off", "shifts": []shift{}},
	map[string]any{"dayType": "day_off", "shifts": []shift{}},
}}

func (e env) template(m string) uuid.UUID {
	e.t.Helper()
	return into[api.Template](e.t, e.call("POST", "/v1/templates", m, cycle).expect(e.t, http.StatusCreated)).Id
}

func (e env) grid(m string, department uuid.UUID, from, to string) api.DepartmentSchedule {
	e.t.Helper()
	return into[api.DepartmentSchedule](e.t, e.call("GET", "/v1/departments/"+department.String()+"/schedule?from="+from+"&to="+to, m, nil).expect(e.t, http.StatusOK))
}

func (e env) published(m string, department uuid.UUID, employment uuid.UUID, date string, shifts ...shift) {
	e.t.Helper()
	e.save(m, draft(employment, date, shifts...))
	e.publish(m, department, date, date, true).expect(e.t, http.StatusOK)
}

func templater(e env) string {
	return e.manager("piotr", organizationScope(), store.PermissionTemplates)
}

func TestT21TemplateWithOffset(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := templater(e)
	a := e.employment(e.person("anna"), e.a, nil)
	id := e.template(m)
	e.call("POST", "/v1/templates/"+id.String()+"/applications", m, map[string]any{"from": "2026-06-01", "to": "2026-06-04", "cycleStart": "2026-06-01",
		"employments": []any{map[string]any{"employmentId": a, "offset": 2}}}).expect(t, http.StatusOK)
	g := e.grid(m, e.a, "2026-06-01", "2026-06-04")
	got := []string{}
	for _, d := range g.Employments[0].Days {
		s := string(d.Draft.DayType)
		if len(d.Draft.Shifts) > 0 {
			s = d.Draft.Shifts[0].Start
		}
		got = append(got, s)
	}
	if want := []string{"day_off", "day_off", "06:00", "18:00"}; len(got) != 4 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Fatalf("days = %v, want %v", got, want)
	}
}

func TestSE01HolidayWorkFromTemplate(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := templater(e)
	a := e.employment(e.person("anna"), e.a, nil)
	e.feedKey(store.TopicHolidays, "2026", &orgv1.Holidays{Year: 2026, Days: []*orgv1.Holiday{{Date: pdate(2026, 6, 4), Name: "Boże Ciało"}}, Version: 1})
	id := e.template(m)
	ws := into[api.Warnings](t, e.call("POST", "/v1/templates/"+id.String()+"/applications", m, map[string]any{"from": "2026-06-01", "to": "2026-06-04",
		"cycleStart": "2026-06-01", "employments": []any{map[string]any{"employmentId": a, "offset": 1}}}).expect(t, http.StatusOK)).Warnings
	found := false
	for _, w := range ws {
		found = found || (w.Kind == api.HolidayWork && w.Date.Format(time.DateOnly) == "2026-06-04")
	}
	if !found {
		t.Fatalf("warnings = %+v, want holiday_work on 4.06", ws)
	}
}

func TestSE02CopyPeriod(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	e.save(m, draft(a, "2026-06-01", shift{"06:00", "14:00", nil}), draft(a, "2026-06-03", shift{"14:00", "22:00", nil}))
	e.publish(m, e.a, "2026-06-01", "2026-06-07", true).expect(t, http.StatusOK)
	e.call("POST", "/v1/copies", m, map[string]any{"employmentIds": []uuid.UUID{a}, "sourceFrom": "2026-06-01", "sourceTo": "2026-06-07",
		"targetFrom": "2026-06-08"}).expect(t, http.StatusOK)
	g := e.grid(m, e.a, "2026-06-08", "2026-06-10")
	d := g.Employments[0].Days
	if d[0].Draft == nil || d[0].Draft.Shifts[0].Start != "06:00" || d[1].Draft != nil || d[2].Draft == nil || d[2].Draft.Shifts[0].Start != "14:00" {
		t.Fatalf("copied days = %+v", d)
	}
}

func TestSE03Availability(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	e.call("PUT", "/v1/me/availability/2026-06-10", token("anna"), map[string]any{"note": "lekarz"}).expect(t, http.StatusNoContent)
	if ws := e.save(m, draft(a, "2026-06-10", shift{"06:00", "14:00", nil})); kinds(ws)[api.Unavailable] != 1 {
		t.Fatalf("warnings = %+v", ws)
	}
	g := e.grid(m, e.a, "2026-06-10", "2026-06-10")
	if u := g.Employments[0].Days[0].Unavailable; u == nil || u.Note == nil || *u.Note != "lekarz" {
		t.Fatalf("grid unavailable = %+v", u)
	}
	e.publish(m, e.a, "2026-06-10", "2026-06-10", true).expect(t, http.StatusOK)
	e.call("PUT", "/v1/me/availability/2026-06-10", token("anna"), map[string]any{}).expect(t, http.StatusConflict, "day_published")
	e.call("DELETE", "/v1/me/availability/2026-06-10", token("anna"), nil).expect(t, http.StatusConflict, "day_published")
	e.call("PUT", "/v1/me/availability/2026-06-11", token("anna"), map[string]any{"startTime": "14:00", "endTime": "18:00"}).expect(t, http.StatusNoContent)
	if ws := e.save(m, draft(a, "2026-06-11", shift{"06:00", "14:00", nil})); kinds(ws)[api.Unavailable] != 0 {
		t.Fatalf("touching shift warned: %+v", ws)
	}
	if ws := e.save(m, draft(a, "2026-06-11", shift{"12:00", "20:00", nil})); kinds(ws)[api.Unavailable] != 1 {
		t.Fatalf("overlapping shift not warned: %+v", ws)
	}
	own := into[api.PersonSchedule](t, e.call("GET", "/v1/persons/"+e.personOf("anna").String()+"/schedule?from=2026-06-01&to=2026-06-30", token("anna"), nil).expect(t, http.StatusOK))
	if len(own.Availability) != 2 {
		t.Fatalf("own availability = %+v", own.Availability)
	}
}

func (e env) absence(employment, person uuid.UUID, state absv1.AbsenceState, from, to time.Time) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.feed(store.TopicAbsences, id, &absv1.Absence{Id: id.String(), EmploymentId: employment.String(), PersonId: person.String(), TypeId: uuid.NewString(),
		Behaviour: absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_ANNUAL_LEAVE, State: state, Version: 1,
		Span: &absv1.Absence_Days{Days: &absv1.DaySpan{From: pdate(from.Year(), from.Month(), from.Day()), To: pdate(to.Year(), to.Month(), to.Day())}}})
	return id
}

func TestSE04ApprovedAbsenceWarns(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	anna := e.person("anna")
	a := e.employment(anna, e.a, nil)
	e.absence(a, anna, absv1.AbsenceState_ABSENCE_STATE_APPROVED, time.Date(2026, 6, 12, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 12, 0, 0, 0, 0, time.UTC))
	e.absence(a, anna, absv1.AbsenceState_ABSENCE_STATE_SUBMITTED, time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	if ws := e.save(m, draft(a, "2026-06-12", shift{"06:00", "14:00", nil})); kinds(ws)[api.Absence] != 1 {
		t.Fatalf("approved absence: %+v", ws)
	}
	if ws := e.save(m, draft(a, "2026-06-15", shift{"06:00", "14:00", nil})); kinds(ws)[api.Absence] != 0 {
		t.Fatalf("submitted absence warned: %+v", ws)
	}
	p := into[api.PublicationProblem](t, e.publish(m, e.a, "2026-06-12", "2026-06-12", false).expect(t, http.StatusUnprocessableEntity))
	if kinds(p.Warnings)[api.Absence] != 1 {
		t.Fatalf("publication warnings = %+v", p.Warnings)
	}
	g := e.grid(m, e.a, "2026-06-12", "2026-06-15")
	if len(g.Employments[0].Days[0].Absences) != 1 || len(g.Employments[0].Days[3].Absences) != 1 || g.Employments[0].Days[3].Absences[0].State != "submitted" {
		t.Fatalf("grid absences = %+v", g.Employments[0].Days)
	}
}

func TestSE05LatePublication(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	e.save(m, draft(a, "2026-05-25", shift{"06:00", "14:00", nil}), draft(a, "2026-05-28", shift{"06:00", "14:00", nil}))
	p := into[api.PublicationProblem](t, e.publish(m, e.a, "2026-05-25", "2026-05-25", false).expect(t, http.StatusUnprocessableEntity))
	if len(p.Warnings) != 1 || p.Warnings[0].Kind != api.LatePublication {
		t.Fatalf("warnings = %+v", p.Warnings)
	}
	e.publish(m, e.a, "2026-05-28", "2026-05-28", false).expect(t, http.StatusOK)
}

func TestSE06PeriodNorm(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	anna := e.person("anna")
	a := e.employment(anna, e.a, nil)
	e.feedKey(store.TopicNorms, a.String()+":2026-06-01", &wtv1.PeriodNorm{EmploymentId: a.String(), PersonId: anna.String(),
		From: pdate(2026, 6, 1), To: pdate(2026, 6, 7), NormMinutes: 2400, Version: 1})
	week := []map[string]any{}
	for _, d := range []string{"2026-06-01", "2026-06-02", "2026-06-03", "2026-06-04", "2026-06-05"} {
		week = append(week, draft(a, d, shift{"06:00", "14:00", nil}))
	}
	e.save(m, week...)
	e.publish(m, e.a, "2026-06-01", "2026-06-07", false).expect(t, http.StatusOK)
	e.save(m, draft(a, "2026-06-06"), draft(a, "2026-06-07"), draft(a, "2026-06-05", shift{"06:00", "13:00", nil}))
	p := into[api.PublicationProblem](t, e.publish(m, e.a, "2026-06-01", "2026-06-07", false).expect(t, http.StatusUnprocessableEntity))
	var norm *api.Warning
	for i, w := range p.Warnings {
		if w.Kind == api.PeriodNorm {
			norm = &p.Warnings[i]
		}
	}
	if norm == nil || *norm.Detail.PlannedMinutes != 2340 || *norm.Detail.NormMinutes != 2400 {
		t.Fatalf("warnings = %+v", p.Warnings)
	}
	g := e.grid(m, e.a, "2026-06-01", "2026-06-07")
	if s := g.Employments[0].Summary; s.NormMinutes == nil || *s.NormMinutes != 2400 || s.PlannedMinutes != 2340 {
		t.Fatalf("summary = %+v", s)
	}
	e.save(m, draft(a, "2026-06-05", shift{"06:00", "14:00", nil}))
	e.publish(m, e.a, "2026-06-01", "2026-06-07", false).expect(t, http.StatusOK)
}

type swapEnv struct {
	env
	m    string
	a, b uuid.UUID
}

func newSwapEnv(t *testing.T) swapEnv {
	e := newEnv(t, nil)
	s := swapEnv{env: e, m: e.manager("piotr", organizationScope())}
	s.a = e.employment(e.person("anna"), e.a, nil)
	s.b = e.employment(e.person("ewa"), e.a, nil)
	e.published(s.m, e.a, s.a, "2026-06-10", shift{"06:00", "14:00", nil})
	e.published(s.m, e.a, s.b, "2026-06-11", shift{"06:00", "14:00", nil})
	return s
}

func (s swapEnv) swap(kind string, partnerDate *string) api.Swap {
	s.t.Helper()
	body := map[string]any{"kind": kind, "requesterEmploymentId": s.a, "requesterDate": "2026-06-10", "partnerEmploymentId": s.b}
	if partnerDate != nil {
		body["partnerDate"] = *partnerDate
	}
	return into[api.SwapResult](s.t, s.call("POST", "/v1/swaps", token("anna"), body).expect(s.t, http.StatusCreated)).Swap
}

func (s swapEnv) day(subject string, employment uuid.UUID, date string) api.PersonDay {
	s.t.Helper()
	view := into[api.PersonSchedule](s.t, s.call("GET", "/v1/persons/"+s.personOf(subject).String()+"/schedule?from="+date+"&to="+date, token(subject), nil).expect(s.t, http.StatusOK))
	for _, e := range view.Employments {
		if e.EmploymentId == employment && len(e.Days) == 1 {
			return e.Days[0]
		}
	}
	s.t.Fatalf("%s has no published %s", subject, date)
	return api.PersonDay{}
}

func TestSE07SwapApproved(t *testing.T) {
	t.Parallel()
	s := newSwapEnv(t)
	y := "2026-06-11"
	sw := s.swap("swap", &y)
	path := "/v1/swaps/" + sw.Id.String()
	s.call("POST", path+"/decision", s.m, map[string]any{"approve": true}).expect(t, http.StatusConflict, "invalid_state")
	s.call("POST", path+"/answer", token("ewa"), map[string]any{"accept": true}).expect(t, http.StatusOK)
	pending := into[api.Swaps](t, s.call("GET", "/v1/swaps/pending", s.m, nil).expect(t, http.StatusOK))
	if len(pending.Swaps) != 1 || pending.Swaps[0].Swap.Stale {
		t.Fatalf("pending = %+v", pending)
	}
	before := s.count(`SELECT count(*) FROM outbox WHERE topic = $1`, store.TopicPlans)
	done := into[api.SwapResult](t, s.call("POST", path+"/decision", s.m, map[string]any{"approve": true}).expect(t, http.StatusOK)).Swap
	if done.State != "approved" {
		t.Fatalf("swap = %+v", done)
	}
	if d := s.day("anna", s.a, "2026-06-10"); d.DayType != "day_off" || !d.Changed {
		t.Fatalf("anna 10.06 = %+v", d)
	}
	if d := s.day("anna", s.a, "2026-06-11"); len(d.Shifts) != 1 || !d.Changed {
		t.Fatalf("anna 11.06 = %+v", d)
	}
	if d := s.day("ewa", s.b, "2026-06-10"); len(d.Shifts) != 1 || d.Shifts[0].Start != "06:00" {
		t.Fatalf("ewa 10.06 = %+v", d)
	}
	if n := s.count(`SELECT count(*) FROM plan_audit WHERE kind = 'swap'`); n != 4 {
		t.Fatalf("swap audit rows = %d", n)
	}
	if n := s.count(`SELECT count(*) FROM outbox WHERE topic = $1`, store.TopicPlans) - before; n != 2 {
		t.Fatalf("plan events = %d, want one per employment month", n)
	}
}

func TestSE08Give(t *testing.T) {
	t.Parallel()
	s := newSwapEnv(t)
	sw := s.swap("give", nil)
	s.call("POST", "/v1/swaps/"+sw.Id.String()+"/answer", token("ewa"), map[string]any{"accept": true}).expect(t, http.StatusOK)
	s.call("POST", "/v1/swaps/"+sw.Id.String()+"/decision", s.m, map[string]any{"approve": true}).expect(t, http.StatusOK)
	if d := s.day("anna", s.a, "2026-06-10"); d.DayType != "day_off" {
		t.Fatalf("anna = %+v", d)
	}
	if d := s.day("ewa", s.b, "2026-06-10"); len(d.Shifts) != 1 {
		t.Fatalf("ewa = %+v", d)
	}
}

func TestSE09CollisionWithOtherEmployment(t *testing.T) {
	t.Parallel()
	s := newSwapEnv(t)
	other := s.employment(s.personOf("ewa"), s.env.b, nil)
	s.published(s.m, s.env.b, other, "2026-06-10", shift{"08:00", "12:00", nil})
	s.call("POST", "/v1/swaps", token("anna"), map[string]any{"kind": "give", "requesterEmploymentId": s.a, "requesterDate": "2026-06-10",
		"partnerEmploymentId": s.b}).expect(t, http.StatusUnprocessableEntity, "collision")
}

func TestSE10StaleAfterPlanChange(t *testing.T) {
	t.Parallel()
	s := newSwapEnv(t)
	sw := s.swap("give", nil)
	s.published(s.m, s.env.a, s.a, "2026-06-10", shift{"07:00", "15:00", nil})
	s.call("POST", "/v1/swaps/"+sw.Id.String()+"/answer", token("ewa"), map[string]any{"accept": true}).expect(t, http.StatusConflict, "stale")
	s.call("POST", "/v1/swaps/"+sw.Id.String()+"/withdraw", token("ewa"), nil).expect(t, http.StatusOK)
}

func TestSE11SwapRules(t *testing.T) {
	t.Parallel()
	s := newSwapEnv(t)
	far := s.employment(s.person("ola"), s.env.b, nil)
	s.call("POST", "/v1/swaps", token("anna"), map[string]any{"kind": "give", "requesterEmploymentId": s.a, "requesterDate": "2026-06-10",
		"partnerEmploymentId": far}).expect(t, http.StatusUnprocessableEntity, "not_same_department")
	s.call("POST", "/v1/swaps", token("anna"), map[string]any{"kind": "give", "requesterEmploymentId": s.a, "requesterDate": "2026-06-12",
		"partnerEmploymentId": s.b}).expect(t, http.StatusUnprocessableEntity, "not_future_published")
	sw := s.swap("give", nil)
	s.call("POST", "/v1/swaps/"+sw.Id.String()+"/answer", token("ewa"), map[string]any{"accept": true}).expect(t, http.StatusOK)
	s.call("POST", "/v1/swaps/"+sw.Id.String()+"/decision", token("ewa"), map[string]any{"approve": true}).expect(t, http.StatusForbidden)
	s.call("POST", "/v1/swaps/"+sw.Id.String()+"/decision", s.m, map[string]any{"approve": false}).expect(t, http.StatusBadRequest, "reason_required")
	rejected := into[api.SwapResult](t, s.call("POST", "/v1/swaps/"+sw.Id.String()+"/decision", s.m, map[string]any{"approve": false, "reason": "brak obsady"}).
		expect(t, http.StatusOK)).Swap
	if rejected.State != "rejected" || *rejected.Reason != "brak obsady" {
		t.Fatalf("rejected = %+v", rejected)
	}
}

func TestSE12WithdrawBeforeDecision(t *testing.T) {
	t.Parallel()
	s := newSwapEnv(t)
	sw := s.swap("give", nil)
	s.call("POST", "/v1/swaps/"+sw.Id.String()+"/answer", token("ewa"), map[string]any{"accept": true}).expect(t, http.StatusOK)
	if w := into[api.SwapResult](t, s.call("POST", "/v1/swaps/"+sw.Id.String()+"/withdraw", token("ewa"), nil).expect(t, http.StatusOK)).Swap; w.State != "withdrawn" {
		t.Fatalf("swap = %+v", w)
	}
	second := s.swap("give", nil)
	s.call("POST", "/v1/swaps/"+second.Id.String()+"/answer", token("ewa"), map[string]any{"accept": true}).expect(t, http.StatusOK)
	s.call("POST", "/v1/swaps/"+second.Id.String()+"/decision", s.m, map[string]any{"approve": true}).expect(t, http.StatusOK)
	s.call("POST", "/v1/swaps/"+second.Id.String()+"/withdraw", token("anna"), nil).expect(t, http.StatusConflict, "invalid_state")
}

func TestSE13Candidates(t *testing.T) {
	t.Parallel()
	s := newSwapEnv(t)
	busy := s.employment(s.person("ola"), s.env.a, nil)
	s.published(s.m, s.env.a, busy, "2026-06-10", shift{"07:00", "15:00", nil})
	c := into[api.Candidates](t, s.call("GET", "/v1/swaps/candidates?employmentId="+s.a.String()+"&date=2026-06-10", token("anna"), nil).expect(t, http.StatusOK))
	if len(c.Candidates) != 1 || c.Candidates[0].EmploymentId != s.b {
		t.Fatalf("candidates = %+v", c)
	}
}

func TestSE14CopiesAndTombstones(t *testing.T) {
	t.Parallel()
	s := newSwapEnv(t)
	anna := s.personOf("anna")
	id := s.absence(s.a, anna, absv1.AbsenceState_ABSENCE_STATE_APPROVED, time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC))
	s.feed(store.TopicAbsences, id, &absv1.Absence{Id: id.String(), EmploymentId: s.a.String(), PersonId: anna.String(), TypeId: uuid.NewString(),
		State: absv1.AbsenceState_ABSENCE_STATE_WITHDRAWN, Version: 2, Span: &absv1.Absence_Hours{Hours: &absv1.HourSpan{Start: timestamppb.Now(), End: timestamppb.Now()}}})
	if n := s.count(`SELECT count(*) FROM absences_copy`); n != 0 {
		t.Fatalf("withdrawn absence kept: %d", n)
	}
	s.call("PUT", "/v1/me/availability/2026-06-25", token("anna"), map[string]any{}).expect(t, http.StatusNoContent)
	s.swap("give", nil)
	s.feed(store.TopicPersons, anna, nil)
	if n := s.count(`SELECT count(*) FROM availability`) + s.count(`SELECT count(*) FROM swaps`); n != 0 {
		t.Fatalf("rows left after tombstone: %d", n)
	}
}
