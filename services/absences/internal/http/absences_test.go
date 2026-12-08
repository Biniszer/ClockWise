package http

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Biniszer/clockwise/services/absences/gen/api"
	absv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/absences/v1"
	schv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/schedules/v1"
	"github.com/Biniszer/clockwise/services/absences/internal/store"
	"github.com/Biniszer/clockwise/services/absences/migrations"
)

var (
	annualLeave = uuid.MustParse("a65e0000-0000-4000-8000-000000000001")
	childCare   = uuid.MustParse("a65e0000-0000-4000-8000-000000000003")
	sickLeave   = uuid.MustParse("a65e0000-0000-4000-8000-00000000000f")
	companyDay  = uuid.MustParse("a65e0000-0000-4000-8000-00000000000e")
)

func (e env) plan(employment, person uuid.UUID, day time.Time, from, to string) {
	e.t.Helper()
	loc, _ := time.LoadLocation("Europe/Warsaw")
	parse := func(s string) time.Time {
		t, err := time.ParseInLocation("2006-01-02 15:04", day.Format(time.DateOnly)+" "+s, loc)
		if err != nil {
			e.t.Fatal(err)
		}
		return t
	}
	month := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	key := []byte(employment.String() + ":" + month.Format("2006-01"))
	payload, err := proto.Marshal(&schv1.PlanMonth{EmploymentId: employment.String(), PersonId: person.String(), Month: pdate(month.Year(), month.Month(), 1),
		Version: 1, Days: []*schv1.DayPlan{{Date: pdate(day.Year(), day.Month(), day.Day()), DayType: schv1.DayType_DAY_TYPE_WORK,
			Shifts: []*schv1.Shift{{Start: timestamppb.New(parse(from)), End: timestamppb.New(parse(to))}}}}})
	if err != nil {
		e.t.Fatal(err)
	}
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		return store.Handlers()[store.TopicPlans](ctx, tx, eventsOf(store.TopicPlans, key, payload))
	}); err != nil {
		e.t.Fatal(err)
	}
}

func ask(employment, typ uuid.UUID, from, to string) map[string]any {
	return map[string]any{"employmentId": employment, "typeId": typ, "from": from, "to": to}
}

func (e env) request(bearer string, body map[string]any) response {
	e.t.Helper()
	return e.call("POST", "/v1/absences", bearer, body)
}

func codes(ws []api.Warning) map[api.WarningCode]int {
	out := map[api.WarningCode]int{}
	for _, w := range ws {
		out[w.Code]++
	}
	return out
}

func (e env) outbox() []*absv1.Absence {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT payload FROM outbox WHERE topic = $1 AND payload IS NOT NULL ORDER BY id`, store.TopicAbsences)
	if err != nil {
		e.t.Fatal(err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		e.t.Fatal(err)
	}
	var out []*absv1.Absence
	for _, p := range payloads {
		var m absv1.Absence
		if err := proto.Unmarshal(p, &m); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, &m)
	}
	return out
}

func (e env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e env) entitle(hr string, employment uuid.UUID, year, days int) {
	e.t.Helper()
	e.call("PUT", "/v1/employments/"+employment.String()+"/entitlements/"+time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC).Format("2006"), hr,
		map[string]any{"days": days}).expect(e.t, http.StatusNoContent)
}

func TestT22LeaveFromPublishedPlan(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	hr := e.manager("kadry", organizationScope())
	anna := e.person("anna")
	a := e.employment(anna, e.a, nil)
	e.entitle(hr, a, 2026, 26)
	e.plan(a, anna, time.Date(2026, 6, 3, 0, 0, 0, 0, time.UTC), "06:00", "18:00")
	res := into[api.AbsenceResult](t, e.request(token("anna"), ask(a, annualLeave, "2026-06-03", "2026-06-03")).expect(t, http.StatusCreated))
	if res.Absence.Minutes != 720 || len(res.Warnings) != 0 || res.Absence.State != api.StateSubmitted {
		t.Fatalf("result = %+v", res)
	}
	own := into[api.PersonAbsences](t, e.call("GET", "/v1/persons/"+anna.String()+"/absences?year=2026", token("anna"), nil).expect(t, http.StatusOK))
	if p := own.Balances[0].Pool; p == nil || p.EntitledMinutes != 208*60 || p.RemainingMinutes != 196*60 || len(own.Absences) != 1 {
		t.Fatalf("balances = %+v", own)
	}
}

func TestAB01DayWithoutPlanThenPublished(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	anna := e.person("anna")
	a := e.employment(anna, e.a, nil)
	p := into[api.Preview](t, e.call("POST", "/v1/absences/preview", token("anna"), ask(a, annualLeave, "2026-06-05", "2026-06-07")).expect(t, http.StatusOK))
	if p.Minutes != 480 || p.Days != 1 || codes(p.Warnings)[api.UsageByNorm] != 1 || codes(p.Warnings)[api.EntitlementMissing] != 1 {
		t.Fatalf("preview = %+v", p)
	}
	e.plan(a, anna, time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC), "06:00", "18:00")
	p = into[api.Preview](t, e.call("POST", "/v1/absences/preview", token("anna"), ask(a, annualLeave, "2026-06-05", "2026-06-07")).expect(t, http.StatusOK))
	if p.Minutes != 720 || codes(p.Warnings)[api.UsageByNorm] != 0 {
		t.Fatalf("preview after plan = %+v", p)
	}
}

func TestAB05HourSpanOnTopic(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	a := e.employment(e.person("anna"), e.a, nil)
	body := ask(a, childCare, "2026-06-03", "2026-06-03")
	body["startTime"], body["endTime"], body["unit"] = "12:00", "16:00", "hours"
	e.request(token("anna"), body).expect(t, http.StatusCreated)
	got := e.outbox()
	h := got[0].GetHours()
	if len(got) != 1 || h == nil || !h.Start.AsTime().Equal(time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)) || !h.End.AsTime().Equal(time.Date(2026, 6, 3, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("outbox = %+v", got)
	}
	if got[0].State != absv1.AbsenceState_ABSENCE_STATE_SUBMITTED || got[0].Behaviour != absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_PAID_ABSENCE {
		t.Fatalf("event = %+v", got[0])
	}
}

func TestAB06StateMachine(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	boss := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	first := into[api.AbsenceResult](t, e.request(token("anna"), ask(a, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusCreated)).Absence
	if into[api.Absence](t, e.call("POST", "/v1/absences/"+first.Id.String()+"/withdraw", token("anna"), nil).expect(t, http.StatusOK)).State != api.StateWithdrawn {
		t.Fatal("not withdrawn")
	}
	second := into[api.AbsenceResult](t, e.request(token("anna"), ask(a, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusCreated)).Absence
	path := "/v1/absences/" + second.Id.String()
	e.call("POST", path+"/decision", boss, map[string]any{"approve": false}).expect(t, http.StatusBadRequest, "reason_required")
	e.call("POST", path+"/decision", boss, map[string]any{"approve": true}).expect(t, http.StatusOK)
	e.call("POST", path+"/withdraw", token("anna"), nil).expect(t, http.StatusConflict, "invalid_state")
	third := into[api.AbsenceResult](t, e.request(token("anna"), ask(a, annualLeave, "2026-06-11", "2026-06-11")).expect(t, http.StatusCreated)).Absence
	rejected := into[api.AbsenceResult](t, e.call("POST", "/v1/absences/"+third.Id.String()+"/decision", boss,
		map[string]any{"approve": false, "reason": "termin zajęty"}).expect(t, http.StatusOK)).Absence
	if rejected.State != api.StateRejected || rejected.Reason == nil || *rejected.Reason != "termin zajęty" {
		t.Fatalf("rejected = %+v", rejected)
	}
	if n := len(e.outbox()); n != 6 {
		t.Fatalf("events = %d, want submit, withdraw, submit, approve, submit, reject", n)
	}
}

func TestAB07CancellationRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	boss := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	ab := into[api.AbsenceResult](t, e.request(token("anna"), ask(a, annualLeave, "2026-06-10", "2026-06-12")).expect(t, http.StatusCreated)).Absence
	path := "/v1/absences/" + ab.Id.String()
	e.call("POST", path+"/cancellation", token("anna"), nil).expect(t, http.StatusConflict, "invalid_state")
	e.call("POST", path+"/decision", boss, map[string]any{"approve": true}).expect(t, http.StatusOK)
	before := len(e.outbox())
	req := into[api.Absence](t, e.call("POST", path+"/cancellation", token("anna"), nil).expect(t, http.StatusOK))
	if req.State != api.StateApproved || req.Cancellation == nil || *req.Cancellation != "requested" || len(e.outbox()) != before {
		t.Fatalf("cancellation request = %+v, events %d -> %d", req, before, len(e.outbox()))
	}
	pending := into[api.Pending](t, e.call("GET", "/v1/absences/pending", boss, nil).expect(t, http.StatusOK))
	if len(pending.Items) != 1 || pending.Items[0].Kind != "cancellation" {
		t.Fatalf("pending = %+v", pending)
	}
	kept := into[api.AbsenceResult](t, e.call("POST", path+"/decision", boss, map[string]any{"approve": false, "reason": "potrzebna"}).expect(t, http.StatusOK)).Absence
	if kept.State != api.StateApproved || *kept.Cancellation != "rejected" {
		t.Fatalf("kept = %+v", kept)
	}
	e.call("POST", path+"/cancellation", token("anna"), nil).expect(t, http.StatusOK)
	done := into[api.AbsenceResult](t, e.call("POST", path+"/decision", boss, map[string]any{"approve": true}).expect(t, http.StatusOK)).Absence
	if done.State != api.StateCancelled || e.outbox()[len(e.outbox())-1].Version != 3 {
		t.Fatalf("cancelled = %+v", done)
	}
	e.clock.Store(time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC).UnixNano())
	past := into[api.AbsenceResult](t, e.call("POST", "/v1/absences/entries", boss, map[string]any{"typeId": annualLeave, "from": "2026-06-15", "to": "2026-06-15",
		"employmentIds": []uuid.UUID{a}}).expect(t, http.StatusCreated))
	_ = past
	entries := into[api.Entries](t, e.call("POST", "/v1/absences/entries", boss, map[string]any{"typeId": annualLeave, "from": "2026-06-16", "to": "2026-06-16",
		"employmentIds": []uuid.UUID{a}}).expect(t, http.StatusCreated))
	e.call("POST", "/v1/absences/"+entries.Absences[0].Id.String()+"/cancellation", token("anna"), nil).expect(t, http.StatusConflict, "invalid_state")
}

func TestAB08Permissions(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	boss := e.manager("piotr", departmentScope(e.a))
	piotr := uuid.Nil
	if err := e.pool.QueryRow(context.Background(), `SELECT person_id FROM identities_copy WHERE 'piotr' = ANY(subjects)`).Scan(&piotr); err != nil {
		t.Fatal(err)
	}
	own := e.employment(piotr, e.a, nil)
	mine := into[api.AbsenceResult](t, e.request(boss, ask(own, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusCreated)).Absence
	e.call("POST", "/v1/absences/"+mine.Id.String()+"/decision", boss, map[string]any{"approve": true}).expect(t, http.StatusForbidden, "own_request")
	b := e.employment(e.person("ewa"), e.b, nil)
	theirs := into[api.AbsenceResult](t, e.request(token("ewa"), ask(b, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusCreated)).Absence
	e.call("POST", "/v1/absences/"+theirs.Id.String()+"/decision", boss, map[string]any{"approve": true}).expect(t, http.StatusForbidden, "forbidden")
	a := e.employment(e.person("anna"), e.a, nil)
	e.request(token("anna"), ask(a, sickLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusForbidden, "type_not_for_employees")
	e.request(token("ewa"), ask(a, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusForbidden, "forbidden")
	e.call("POST", "/v1/absences/entries", boss, map[string]any{"typeId": sickLeave, "from": "2026-06-10", "to": "2026-06-12", "employmentIds": []uuid.UUID{a}}).
		expect(t, http.StatusCreated)
	e.request(token("anna"), ask(a, annualLeave, "2026-06-12", "2026-06-12")).expect(t, http.StatusUnprocessableEntity, "overlapping_absence")
	e.call("POST", "/v1/absences/entries", boss, map[string]any{"typeId": sickLeave, "from": "2026-06-10", "to": "2026-06-12", "employmentIds": []uuid.UUID{b}}).
		expect(t, http.StatusForbidden, "forbidden")
}

func TestAB09CompanyDayOffForDepartment(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	child := uuid.New()
	e.department(child, &e.a, nil)
	boss := e.manager("piotr", departmentScope(e.a))
	a := e.employment(e.person("anna"), e.a, nil)
	c := e.employment(e.person("ola"), child, nil)
	e.employment(e.person("ewa"), e.b, nil)
	res := into[api.Entries](t, e.call("POST", "/v1/absences/entries", boss, map[string]any{"typeId": companyDay, "from": "2026-06-05", "to": "2026-06-05",
		"departmentId": e.a}).expect(t, http.StatusCreated))
	got := map[uuid.UUID]bool{}
	for _, ab := range res.Absences {
		got[ab.EmploymentId] = ab.State == api.StateApproved
	}
	if len(got) != 2 || !got[a] || !got[c] {
		t.Fatalf("entries = %+v, want anna (A) and ola (subdepartment of A)", got)
	}
	e.call("POST", "/v1/absences/entries", boss, map[string]any{"typeId": companyDay, "from": "2026-06-05", "to": "2026-06-05", "departmentId": e.b}).
		expect(t, http.StatusForbidden, "forbidden")
}

func TestAB10StarterTypesSurviveMigrate(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	if n := e.count(`SELECT count(*) FROM absence_types`); n != 21 {
		t.Fatalf("starter types = %d", n)
	}
	admin := e.manager("admin", organizationScope(), store.PermissionConfigure)
	body := map[string]any{"name": "Urlop wypoczynkowy (zmieniony)", "behaviour": "annual_leave", "employeeRequest": true, "active": true,
		"limitKind": "pool", "limitParams": map[string]any{}}
	e.call("PUT", "/v1/absence-types/"+annualLeave.String(), admin, body).expect(t, http.StatusOK)
	e.call("PUT", "/v1/absence-types/"+annualLeave.String(), token("nobody"), body).expect(t, http.StatusForbidden)
	if err := migrations.Up(context.Background(), e.pool); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM absence_types WHERE name = 'Urlop wypoczynkowy (zmieniony)'`); n != 1 {
		t.Fatal("edited starter type overwritten")
	}
	bad := map[string]any{"name": "x", "behaviour": "sick", "employeeRequest": true, "active": true, "limitKind": "pool", "limitParams": map[string]any{}}
	e.call("POST", "/v1/absence-types", admin, bad).expect(t, http.StatusBadRequest, "invalid_limit")
}

func TestAB12PersonTombstone(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	hr := e.manager("kadry", organizationScope())
	anna := e.person("anna")
	a := e.employment(anna, e.a, nil)
	e.entitle(hr, a, 2026, 26)
	e.request(token("anna"), ask(a, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusCreated)
	e.request(token("anna"), ask(a, annualLeave, "2026-06-11", "2026-06-11")).expect(t, http.StatusCreated)
	e.feed(store.TopicPersons, anna, nil)
	if n := e.count(`SELECT count(*) FROM absences`) + e.count(`SELECT count(*) FROM leave_entitlements`); n != 0 {
		t.Fatalf("rows left: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM outbox WHERE topic = $1 AND payload IS NULL`, store.TopicAbsences); n != 2 {
		t.Fatalf("tombstones = %d", n)
	}
}

func TestAB14PendingInScopeOldestFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	boss := e.manager("piotr", departmentScope(e.a))
	a := e.employment(e.person("anna"), e.a, nil)
	b := e.employment(e.person("ewa"), e.b, nil)
	first := into[api.AbsenceResult](t, e.request(token("anna"), ask(a, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusCreated)).Absence
	e.clock.Add(int64(time.Minute))
	e.request(token("ewa"), ask(b, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusCreated)
	e.request(token("anna"), ask(a, annualLeave, "2026-06-11", "2026-06-11")).expect(t, http.StatusCreated)
	p := into[api.Pending](t, e.call("GET", "/v1/absences/pending", boss, nil).expect(t, http.StatusOK))
	if len(p.Items) != 2 || p.Items[0].Absence.Id != first.Id || p.Items[0].LastName != "anna" || codes(p.Items[0].Warnings)[api.EntitlementMissing] != 1 {
		t.Fatalf("pending = %+v", p)
	}
	e.call("GET", "/v1/absences/pending", token("anna"), nil).expect(t, http.StatusForbidden)
}

func TestT24OnDemandViaAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	hr := e.manager("kadry", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	e.entitle(hr, a, 2026, 26)
	onDemand := uuid.MustParse("a65e0000-0000-4000-8000-000000000002")
	for _, d := range []string{"2026-06-08", "2026-06-09", "2026-06-10", "2026-06-11"} {
		e.request(token("anna"), ask(a, onDemand, d, d)).expect(t, http.StatusCreated)
	}
	e.request(token("anna"), ask(a, onDemand, "2026-06-12", "2026-06-12")).expect(t, http.StatusUnprocessableEntity, "on_demand_exceeded")
}
