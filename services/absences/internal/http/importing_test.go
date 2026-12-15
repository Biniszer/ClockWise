package http

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/absences/gen/api"
	orgv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/absences/internal/store"
)

func (e env) upload(path, bearer string, file []byte, fields map[string]string) response {
	e.t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("file", "pools")
	if err == nil {
		_, err = part.Write(file)
	}
	for k, v := range fields {
		if err == nil {
			err = w.WriteField(k, v)
		}
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		e.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.url+path, &body)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	r := response{status: resp.StatusCode, body: out.Bytes()}
	var p struct{ Code string }
	_ = json.Unmarshal(r.body, &p)
	r.code = p.Code
	return r
}

func acknowledged(c api.ImportCounts) map[string]string {
	raw, _ := json.Marshal(c)
	return map[string]string{"acknowledgedCounts": string(raw)}
}

func TestEntitlementImportPreviewsThenSavesTheOpeningBalance(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	hr := e.manager("hr", organizationScope())
	anna := uuid.Must(uuid.NewV7())
	number := "E1"
	e.feed(store.TopicPersons, anna, &orgv1.Person{Id: anna.String(), FirstName: "Anna", LastName: "Pula", EmployeeNumber: &number, Version: 1})
	e.feed(store.TopicIdentities, anna, &orgv1.Identities{PersonId: anna.String(), Subjects: []string{"anna"}, Version: 1})
	e.employment(anna, e.a, nil)
	const header = "employeeNumber,employmentFrom,year,days,carriedOver,usedOutside,onDemandUsedOutside\n"
	good := header + "E1,2025-01-01,2026,20,2d 4h,3d,1\n"
	bad := good + "E9,2025-01-01,2026,20,,,\nE1,2024-01-01,2026,20,,,\nE1,2025-01-01,2026,20,5x,,\n"

	p := into[api.ImportPreview](t, e.upload("/v1/imports/entitlements?dryRun=true", hr, []byte(bad), nil).expect(t, http.StatusOK))
	if p.Counts != (api.ImportCounts{Create: 1, Error: 3}) || p.Rows[1].Errors[0].Code != "unknown_person" ||
		p.Rows[2].Errors[0].Code != "unknown_employment" || p.Rows[3].Errors[0] != (api.ImportFieldError{Field: "carriedOver", Code: "invalid"}) {
		t.Fatalf("preview = %+v", p)
	}
	e.upload("/v1/imports/entitlements", hr, []byte(bad), acknowledged(p.Counts)).expect(t, http.StatusUnprocessableEntity)
	e.upload("/v1/imports/entitlements", hr, []byte(good), acknowledged(api.ImportCounts{Update: 1})).expect(t, http.StatusConflict, "import_changed")
	result := into[api.ImportResult](t, e.upload("/v1/imports/entitlements", hr, []byte(good), acknowledged(api.ImportCounts{Create: 1})).expect(t, http.StatusOK))
	if result != (api.ImportResult{Created: 1}) {
		t.Fatalf("result = %+v", result)
	}
	again := into[api.ImportResult](t, e.upload("/v1/imports/entitlements", hr, []byte(good), acknowledged(api.ImportCounts{Unchanged: 1})).expect(t, http.StatusOK))
	if again != (api.ImportResult{Unchanged: 1}) {
		t.Fatalf("again = %+v", again)
	}

	own := into[api.PersonAbsences](t, e.call("GET", "/v1/persons/"+anna.String()+"/absences?year=2026", token("anna"), nil).expect(t, http.StatusOK))
	pool := own.Balances[0].Pool
	if pool == nil || pool.EntitledMinutes != 20*480 || pool.CarryOverMinutes != 2*480+240 || pool.UsedOutsideMinutes != 3*480 ||
		pool.RemainingMinutes != (20+2-3)*480+240 {
		t.Fatalf("pool = %+v", pool)
	}
	e.upload("/v1/imports/entitlements?dryRun=true", token("anna"), []byte(good), nil).expect(t, http.StatusForbidden, "forbidden")
	e.upload("/v1/imports/entitlements?dryRun=true", hr, bytes.Repeat([]byte("x"), 5<<20+1), nil).expect(t, http.StatusRequestEntityTooLarge, "import_too_large")
	e.upload("/v1/imports/entitlements?dryRun=true", hr, []byte("employeeNumber\nE1\n"), nil).expect(t, http.StatusBadRequest)
}
