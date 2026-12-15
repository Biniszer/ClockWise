package http

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/services/reports/gen/api"
	orgv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/organization/v1"
	worktimev1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/worktime/v1"
	"github.com/Biniszer/clockwise/services/reports/internal/reports"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
)

func payroll(e env, bearer string) uuid.UUID {
	e.t.Helper()
	return into[api.ExportTemplate](e.t, e.call("POST", "/v1/export-templates", bearer, map[string]any{"name": "Płace",
		"definition": map[string]any{"format": "csv", "numbers": "minutes", "decimalSeparator": ",", "csvSeparator": "semicolon",
			"csvHeader": true, "columns": []map[string]any{
				{"source": "employee_number", "code": "NR"},
				{"source": "measure", "measure": "worked", "code": "S01"},
				{"source": "bank_payout", "code": "S02"},
			}}}).expect(e.t, http.StatusCreated)).Id
}

func (e env) numbered(number string) (uuid.UUID, uuid.UUID) {
	e.t.Helper()
	person := uuid.Must(uuid.NewV7())
	e.feed(store.TopicPersons, person, &orgv1.Person{Id: person.String(), FirstName: "A", LastName: number, EmployeeNumber: &number, Version: 1})
	return person, e.employment(person, in(staff(e), 2025, 1, 1))
}

func (e env) closing(person, employment uuid.UUID, state worktimev1.ClosingState, worked, version int64) {
	e.t.Helper()
	raw, err := proto.Marshal(&worktimev1.Closing{EmploymentId: employment.String(), PersonId: person.String(),
		PeriodFrom: pdate(2026, 3, 1), PeriodTo: pdate(2026, 3, 31), State: state, Measures: map[string]int64{"worked": worked},
		BankPayoutMinutes: 15, Version: version})
	if err != nil {
		e.t.Fatal(err)
	}
	e.feedKey(store.TopicClosings, employment.String()+":2026-03-01", raw)
}

func exportFile(e env, bearer string, id uuid.UUID) (string, string) {
	e.t.Helper()
	r := e.call("GET", "/v1/exports/"+id.String()+"/file", bearer, nil).expect(e.t, http.StatusOK)
	return string(r.body), r.header.Get("Content-Disposition")
}

func TestT27AndT28ExportsAreBlockedThenCorrected(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	hr := e.user("hr", organizationScope(), store.PermissionExport, store.PermissionExportTemplate)
	tpl := payroll(e, hr)
	clerk := e.user("clerk", organizationScope(), store.PermissionExport)
	e.call("POST", "/v1/export-templates", clerk, map[string]any{"name": "x", "definition": map[string]any{}}).expect(t, http.StatusBadRequest)
	ana, anaJob := e.numbered("E-02")
	bob, bobJob := e.numbered("E-01")
	_, carlJob := e.numbered("E-03")
	e.closing(ana, anaJob, worktimev1.ClosingState_CLOSING_STATE_CLOSED, 9600, 1)
	e.closing(bob, bobJob, worktimev1.ClosingState_CLOSING_STATE_CHANGED_AFTER_CLOSE, 9000, 2)
	body := map[string]any{"templateId": tpl, "periodContaining": "2026-03-15", "filters": staffOnly(e)}

	blocked := into[api.ExportBlocked](t, e.call("POST", "/v1/exports", clerk, body).expect(t, http.StatusUnprocessableEntity, "export_blocked"))

	reasons := map[uuid.UUID]api.BlockReason{}
	for _, it := range blocked.Items {
		reasons[it.EmploymentId] = it.Reason
	}
	if len(reasons) != 2 || reasons[bobJob] != "changed_after_close" || reasons[carlJob] != "not_closed" {
		t.Fatalf("blocked = %+v", blocked.Items)
	}
	e.closing(bob, bobJob, worktimev1.ClosingState_CLOSING_STATE_CLOSED, 9000, 3)
	e.closing(uuid.Nil, carlJob, worktimev1.ClosingState_CLOSING_STATE_CLOSED, 480, 1)
	if _, err := e.pool.Exec(context.Background(), `UPDATE closings_copy c SET person_id = e.person_id FROM employments_copy e WHERE e.id = c.employment_id`); err != nil {
		t.Fatal(err)
	}
	first := into[api.Export](t, e.call("POST", "/v1/exports", clerk, body).expect(t, http.StatusCreated))
	if first.Items != 3 || first.Corrects != nil {
		t.Fatalf("first export = %+v", first)
	}
	file, _ := exportFile(e, clerk, first.Id)
	if file != "NR;S01;S02\nE-01;9000;15\nE-02;9600;15\nE-03;480;15\n" {
		t.Fatalf("file = %q", file)
	}
	e.call("POST", "/v1/exports", clerk, body).expect(t, http.StatusConflict, "nothing_changed")

	e.closing(ana, anaJob, worktimev1.ClosingState_CLOSING_STATE_REOPENED, 9600, 2)
	e.call("POST", "/v1/exports", clerk, body).expect(t, http.StatusUnprocessableEntity, "export_blocked")
	e.closing(ana, anaJob, worktimev1.ClosingState_CLOSING_STATE_CLOSED, 9660, 3)
	second := into[api.Export](t, e.call("POST", "/v1/exports", clerk, body).expect(t, http.StatusCreated))

	if second.Corrects == nil || *second.Corrects != first.Id {
		t.Fatalf("second export = %+v", second)
	}
	file, disposition := exportFile(e, clerk, second.Id)
	if file != "NR;S01;S02\nE-01;9000;15\nE-02;9660;15\nE-03;480;15\n" || !strings.Contains(disposition, "korekta-"+first.Id.String()) {
		t.Fatalf("correction file %q, %q", file, disposition)
	}
	list := into[api.Exports](t, e.call("GET", "/v1/exports?limit=1", clerk, nil).expect(t, http.StatusOK))
	if len(list.Items) != 1 || list.Items[0].Id != second.Id || list.NextCursor == nil {
		t.Fatalf("history = %+v", list)
	}
	e.call("GET", "/v1/exports", e.user("nobody", organizationScope(), store.PermissionRun), nil).expect(t, http.StatusForbidden)
}

func TestTheSameClosingsGiveTheSameFile(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	hr := e.user("hr", organizationScope(), store.PermissionExport, store.PermissionExportTemplate)
	for _, n := range []string{"E-3", "E-1", "E-2"} {
		p, j := e.numbered(n)
		e.closing(p, j, worktimev1.ClosingState_CLOSING_STATE_CLOSED, 100, 1)
	}
	a := into[api.Export](t, e.call("POST", "/v1/exports", hr, map[string]any{"templateId": payroll(e, hr), "periodContaining": "2026-03-15", "filters": staffOnly(e)}).
		expect(t, http.StatusCreated))
	b := into[api.Export](t, e.call("POST", "/v1/exports", hr, map[string]any{"templateId": payroll(e, hr), "periodContaining": "2026-03-31", "filters": staffOnly(e)}).
		expect(t, http.StatusCreated))
	fa, _ := exportFile(e, hr, a.Id)
	fb, _ := exportFile(e, hr, b.Id)
	if fa != fb || !strings.HasPrefix(fa, "NR;S01;S02\nE-1;") {
		t.Fatalf("files differ:\n%s\n%s", fa, fb)
	}
}

func TestALargeExportStreamsInsteadOfHoldingTheFile(t *testing.T) {
	if testing.Short() {
		t.Skip("100 000 closings")
	}
	t.Parallel()
	e := newEnv(t)
	hr := e.user("hr", organizationScope(), store.PermissionExport, store.PermissionExportTemplate)
	tpl := payroll(e, hr)
	ctx := context.Background()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO persons_copy (id, first_name, last_name, employee_number, version)
		SELECT md5('p' || i)::uuid, 'A', 'N' || i, lpad(i::text, 6, '0'), 1 FROM generate_series(1, 100000) i`, nil},
		{`INSERT INTO employments_copy (id, person_id, start_date, department, fte, version)
		SELECT md5('e' || i)::uuid, md5('p' || i)::uuid, '2025-01-01',
			jsonb_build_array(jsonb_build_object('from', '2025-01-01T00:00:00Z', 'value', $1::text)), '[]', 1
		FROM generate_series(1, 100000) i`, []any{staff(e).String()}},
		{`INSERT INTO closings_copy (employment_id, period_from, period_to, person_id, state, measures, bank_balance, bank_payout, version)
		SELECT md5('e' || i)::uuid, '2026-03-01', '2026-03-31', md5('p' || i)::uuid, 'closed',
			(SELECT jsonb_object_agg(m, i % 600) FROM unnest(ARRAY['worked','night','presence_net','overtime_daily_lower',
				'overtime_daily_higher','sunday_holiday_work','lateness','absence.sick','absence.annual_leave','time_bank_balance']) m),
			0, 0, 1
		FROM generate_series(1, 100000) i`, nil},
	} {
		if _, err := e.pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				runtime.ReadMemStats(&m)
				if m.HeapInuse > peak.Load() {
					peak.Store(m.HeapInuse)
				}
			}
		}
	}()
	start := time.Now()
	hrID, ok, err := e.store.PersonBySubject(ctx, "hr")
	if err != nil || !ok {
		t.Fatalf("hr: %v %v", ok, err)
	}
	x, err := e.store.RunExport(ctx, hrID, store.ExportInput{TemplateID: tpl, PeriodContaining: time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC),
		Filters: reports.Filters{Departments: []reports.DepartmentFilter{{ID: staff(e), Subtree: true}}, PersonIDs: []uuid.UUID{}, EmploymentIDs: []uuid.UUID{}}})
	took := time.Since(start)
	close(stop)
	<-sampled
	if err != nil {
		t.Fatal(err)
	}
	growth := uint64(0)
	if p := peak.Load(); p > before.HeapInuse {
		growth = p - before.HeapInuse
	}
	t.Logf("export of %d closings: %v, heap growth %d MiB", x.Items, took, growth>>20)
	if x.Items != 100000 {
		t.Fatalf("items %d", x.Items)
	}
	if growth > 64<<20 {
		t.Fatalf("heap grew by %d MiB, limit 64 MiB", growth>>20)
	}
}

func staff(e env) uuid.UUID {
	id := uuid.NewSHA1(e.root, []byte("staff"))
	if e.count(`SELECT count(*) FROM departments_copy WHERE id = $1`, id) == 0 {
		e.department(id, &e.root, "Kadry płacowe")
	}
	return id
}

func staffOnly(e env) map[string]any {
	return map[string]any{"departments": []map[string]any{{"id": staff(e), "subtree": true}}, "personIds": []any{}, "employmentIds": []any{}}
}
