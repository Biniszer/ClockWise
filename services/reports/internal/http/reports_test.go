package http

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protodelim"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/services/reports/gen/api"
	reportsv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/reports/v1"
	worktimev1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/worktime/v1"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
)

func definition(grouping string) map[string]any {
	return map[string]any{
		"level": "day", "grouping": grouping,
		"filters": map[string]any{"departments": []any{}, "personIds": []any{}, "employmentIds": []any{}},
		"columns": []map[string]any{
			{"id": "name", "label": "Nazwisko", "kind": "attribute", "attribute": "last_name"},
			{"id": "date", "label": "Dzień", "kind": "attribute", "attribute": "date"},
			{"id": "worked", "label": "Praca", "kind": "measure", "measure": "worked"},
			{"id": "per_night", "label": "Praca / noc", "kind": "expression", "expression": "worked / night"},
		},
	}
}

func template(e env, bearer string, shared bool) api.Template {
	e.t.Helper()
	return into[api.Template](e.t, e.call("POST", "/v1/report-templates", bearer,
		map[string]any{"name": "Czas pracy", "shared": shared, "definition": definition("employment")}).expect(e.t, http.StatusCreated))
}

func order(e env, bearer string, tpl uuid.UUID, from, to string) uuid.UUID {
	e.t.Helper()
	return into[api.Accepted](e.t, e.call("POST", "/v1/reports", bearer,
		map[string]any{"templateId": tpl, "from": from, "to": to}).expect(e.t, http.StatusAccepted)).Id
}

func items(e env, id uuid.UUID) []*reportsv1.ReportItem {
	e.t.Helper()
	body, err := e.files.Get(context.Background(), store.ItemsPath(id))
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	z, err := zstd.NewReader(body)
	if err != nil {
		e.t.Fatal(err)
	}
	defer z.Close()
	r := bufio.NewReader(z)
	var out []*reportsv1.ReportItem
	for {
		var it reportsv1.ReportItem
		if err := protodelim.UnmarshalFrom(r, &it); err != nil {
			if errors.Is(err, io.EOF) {
				return out
			}
			e.t.Fatal(err)
		}
		out = append(out, &it)
	}
}

func TestT26TheOrderHoldsOnlyTheDaysInTheOrderersScope(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	production, warehouse := uuid.New(), uuid.New()
	e.department(production, &e.root, "Produkcja")
	e.department(warehouse, &e.root, "Magazyn")
	anna := e.person("anna")
	employment := e.employment(anna, in(production, 2025, 1, 1), in(warehouse, 2026, 2, 15))
	boss := e.person("boss")
	e.grant(e.employment(boss, in(production, 2025, 1, 1)), departmentScope(production), store.PermissionRun)
	bearer := token("boss")
	tpl := template(e, bearer, false)

	id := order(e, bearer, tpl.Id, "2026-01-01", "2026-03-31")

	got := items(e, id)
	var annas []*reportsv1.ReportItem
	for _, it := range got {
		if it.EmploymentId == employment.String() {
			annas = append(annas, it)
		}
	}
	if len(annas) != 1 || annas[0].From.Month != 1 || annas[0].From.Day != 1 || annas[0].To.Month != 2 || annas[0].To.Day != 14 {
		t.Fatalf("anna's items = %v", annas)
	}
	var payload []byte
	if err := e.pool.QueryRow(context.Background(), `SELECT payload FROM outbox WHERE topic = $1`, store.TopicRequests).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var request reportsv1.ReportRequest
	if err := proto.Unmarshal(payload, &request); err != nil {
		t.Fatal(err)
	}
	if request.Id != id.String() || request.ItemCount != int64(len(got)) || request.Level != reportsv1.Level_LEVEL_DAY {
		t.Fatalf("request = %v", &request)
	}
	measures := map[string]bool{}
	for _, c := range request.Columns {
		measures[c.GetMeasure()] = true
	}
	if !measures["worked"] || !measures["night"] || len(request.Columns) != 3 {
		t.Fatalf("columns = %v", request.Columns)
	}
	report := into[api.Report](t, e.call("GET", "/v1/reports/"+id.String(), bearer, nil).expect(t, http.StatusOK))
	if report.State != "queued" || report.TemplateName != "Czas pracy" {
		t.Fatalf("report = %+v", report)
	}
	e.call("GET", "/v1/reports/"+id.String(), token("anna"), nil).expect(t, http.StatusNotFound)
}

func TestTemplateRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := e.user("owner", organizationScope(), store.PermissionRun, store.PermissionManage)
	stranger := e.user("stranger", organizationScope(), store.PermissionRun)
	shared := template(e, owner, true)
	private := template(e, owner, false)
	e.call("POST", "/v1/report-templates", stranger, map[string]any{"name": "x", "shared": true, "definition": definition("none")}).
		expect(t, http.StatusForbidden, "forbidden")

	e.call("GET", "/v1/report-templates/"+shared.Id.String(), stranger, nil).expect(t, http.StatusOK)
	e.call("GET", "/v1/report-templates/"+private.Id.String(), stranger, nil).expect(t, http.StatusNotFound)
	body := map[string]any{"name": "zmiana", "shared": true, "definition": definition("none")}
	e.call("PUT", "/v1/report-templates/"+shared.Id.String(), stranger, body, "If-Match", `"1"`).expect(t, http.StatusForbidden, "forbidden")
	e.call("PUT", "/v1/report-templates/"+shared.Id.String(), owner, body).expect(t, http.StatusPreconditionRequired)
	e.call("PUT", "/v1/report-templates/"+shared.Id.String(), owner, body, "If-Match", `"7"`).expect(t, http.StatusPreconditionFailed)
	r := e.call("PUT", "/v1/report-templates/"+shared.Id.String(), owner, body, "If-Match", `"1"`).expect(t, http.StatusOK)
	if r.header.Get("ETag") != `"2"` {
		t.Fatalf("etag %q", r.header.Get("ETag"))
	}
	list := into[api.Templates](t, e.call("GET", "/v1/report-templates", stranger, nil).expect(t, http.StatusOK))
	if len(list.Items) != 1 || list.Items[0].Name != "zmiana" {
		t.Fatalf("stranger sees %+v", list.Items)
	}
	bad := definition("none")
	bad["columns"] = []map[string]any{{"id": "x", "label": "x", "kind": "expression", "expression": "worked * (night"}}
	p := into[api.Problem](t, e.call("POST", "/v1/report-templates", owner, map[string]any{"name": "x", "shared": false, "definition": bad}).
		expect(t, http.StatusBadRequest, "invalid_expression"))
	if p.Position == nil || *p.Position != 15 || p.ColumnId == nil || *p.ColumnId != "x" {
		t.Fatalf("problem = %+v", p)
	}
	e.call("DELETE", "/v1/report-templates/"+private.Id.String(), owner, nil, "If-Match", `"1"`).expect(t, http.StatusNoContent)
}

func TestOrdersThatCannotRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	other := e.person("other")
	e.employment(other, in(e.root, 2025, 1, 1))
	bearer := e.user("self", selfScope(), store.PermissionRun)
	self := template(e, bearer, false)
	e.call("POST", "/v1/reports", bearer, map[string]any{"templateId": self.Id, "from": "2026-01-01", "to": "2026-01-31",
		"filters": map[string]any{"departments": []any{}, "personIds": []any{other}, "employmentIds": []any{}}}).
		expect(t, http.StatusUnprocessableEntity, "empty_scope")
	six := []uuid.UUID{other, other, other, other, other, other}
	e.call("POST", "/v1/report-templates/preview", bearer, map[string]any{"definition": definition("none"), "personIds": six,
		"from": "2026-01-01", "to": "2026-01-31"}).expect(t, http.StatusBadRequest)
	e.call("GET", "/v1/report-templates", token("other"), nil).expect(t, http.StatusForbidden)
}

func resultFile(t *testing.T, results ...*worktimev1.EmploymentResult) []byte {
	t.Helper()
	var buf bytes.Buffer
	z, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if _, err := protodelim.MarshalTo(z, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAResultBecomesAPagedTableAndFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	bearer := e.user("hr", organizationScope(), store.PermissionRun)
	anna := e.person("Nowak")
	employment := e.employment(anna, in(e.root, 2025, 1, 1))
	tpl := template(e, bearer, false)
	id := order(e, bearer, tpl.Id, "2026-03-02", "2026-03-03")
	ctx := context.Background()
	path := "report-results/" + id.String() + ".pb.zst"
	day := func(d int32, worked, night int64) *worktimev1.DayMeasures {
		m := &worktimev1.DayMeasures{Date: pdate(2026, 3, d), Measures: map[string]int64{"worked": worked, "night": night}, Values: map[string]float64{}}
		if night != 0 {
			m.Values["per_night"] = float64(worked) / float64(night)
		}
		return m
	}
	file := resultFile(t, &worktimev1.EmploymentResult{EmploymentId: employment.String(), PersonId: anna.String(),
		Days: []*worktimev1.DayMeasures{day(2, 480, 60), day(3, 300, 0)}})
	if err := e.files.Put(ctx, path, bytes.NewReader(file)); err != nil {
		t.Fatal(err)
	}
	e.call("GET", "/v1/reports/"+id.String()+"/rows", bearer, nil).expect(t, http.StatusConflict, "report_not_ready")
	outcome, err := proto.Marshal(&worktimev1.ReportOutcome{Id: id.String(), State: worktimev1.ReportState_REPORT_STATE_DONE, Path: path, Rows: 2})
	if err != nil {
		t.Fatal(err)
	}
	e.feedRaw(store.TopicResults, id, outcome)
	e.feedRaw(store.TopicResults, id, outcome)

	if found, err := e.store.BuildNext(ctx); !found || err != nil {
		t.Fatalf("build: %v %v", found, err)
	}

	report := into[api.Report](t, e.call("GET", "/v1/reports/"+id.String(), bearer, nil).expect(t, http.StatusOK))
	if report.State != "done" || report.Rows == nil || *report.Rows != 4 {
		t.Fatalf("report = %+v", report)
	}
	first := into[api.Rows](t, e.call("GET", "/v1/reports/"+id.String()+"/rows?limit=3", bearer, nil).expect(t, http.StatusOK))
	if len(first.Rows) != 3 || first.NextCursor == nil || first.Total != 4 || len(first.Columns) != 4 {
		t.Fatalf("first page = %+v", first)
	}
	if c := first.Rows[0].Cells; *c[0].Text != "Nowak" || *c[1].Text != "2026-03-02" || *c[2].Number != 480 || *c[3].Number != 8 {
		t.Fatalf("row = %+v", c)
	}
	if c := first.Rows[1].Cells; c[3].Number != nil || c[3].Text != nil {
		t.Fatalf("division by zero gave %+v", c[3])
	}
	if c := first.Rows[2]; c.Kind != "subtotal" || *c.Cells[2].Number != 780 || *c.Cells[3].Number != 13 {
		t.Fatalf("subtotal = %+v", c)
	}
	rest := into[api.Rows](t, e.call("GET", "/v1/reports/"+id.String()+"/rows?cursor="+*first.NextCursor, bearer, nil).expect(t, http.StatusOK))
	if len(rest.Rows) != 1 || rest.Rows[0].Kind != "total" || rest.NextCursor != nil {
		t.Fatalf("rest = %+v", rest)
	}
	csv := string(e.call("GET", "/v1/reports/"+id.String()+"/file?format=csv", bearer, nil).expect(t, http.StatusOK).body)
	if !strings.HasPrefix(csv, "Nazwisko,Dzień,Praca,Praca / noc\nNowak,2026-03-02,480,8\nNowak,2026-03-03,300,\n") {
		t.Fatalf("csv = %q", csv)
	}
	for _, f := range []string{"xlsx", "html", "pdf"} {
		if body := e.call("GET", "/v1/reports/"+id.String()+"/file?format="+f, bearer, nil).expect(t, http.StatusOK).body; len(body) == 0 {
			t.Fatalf("%s empty", f)
		}
	}
	if _, err := e.pool.Exec(ctx, `UPDATE report_jobs SET row_count = 10001 WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	e.call("GET", "/v1/reports/"+id.String()+"/file?format=pdf", bearer, nil).expect(t, http.StatusUnprocessableEntity, "too_many_rows")
	e.call("GET", "/v1/reports/"+id.String()+"/file?format=csv", bearer, nil).expect(t, http.StatusOK)

	e.clock.Add(int64(store.Retention + time.Minute))
	if n, err := e.store.Expire(ctx); n != 1 || err != nil {
		t.Fatalf("expired %d, %v", n, err)
	}
	e.call("GET", "/v1/reports/"+id.String(), bearer, nil).expect(t, http.StatusNotFound)
	if _, err := e.files.Get(ctx, store.TablePath(id)); err == nil {
		t.Fatal("table file kept after expiry")
	}
}

func TestAFailedOutcomeFailsTheReport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	bearer := e.user("hr", organizationScope(), store.PermissionRun)
	tpl := template(e, bearer, false)
	id := order(e, bearer, tpl.Id, "2026-03-02", "2026-03-03")
	outcome, err := proto.Marshal(&worktimev1.ReportOutcome{Id: id.String(), State: worktimev1.ReportState_REPORT_STATE_FAILED, Error: "boom"})
	if err != nil {
		t.Fatal(err)
	}
	e.feedRaw(store.TopicResults, id, outcome)
	report := into[api.Report](t, e.call("GET", "/v1/reports/"+id.String(), bearer, nil).expect(t, http.StatusOK))
	if report.State != "failed" || report.Error == nil || *report.Error != "boom" {
		t.Fatalf("report = %+v", report)
	}
	list := into[api.Reports](t, e.call("GET", "/v1/reports?limit=1", bearer, nil).expect(t, http.StatusOK))
	if len(list.Items) != 1 || list.Items[0].Id != id || list.NextCursor != nil {
		t.Fatalf("list = %+v", list)
	}
}
