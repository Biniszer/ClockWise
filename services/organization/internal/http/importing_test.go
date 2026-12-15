package http

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/Biniszer/clockwise/services/organization/gen/api"
)

func (e env) upload(path string, file []byte, fields map[string]string) response {
	e.t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("file", "persons")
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
	if e.token != "" {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	if _, err := out.ReadFrom(resp.Body); err != nil {
		e.t.Fatal(err)
	}
	r := response{status: resp.StatusCode, body: out.Bytes()}
	if resp.StatusCode >= 400 {
		_ = json.Unmarshal(r.body, &r.problem)
	}
	return r
}

func acknowledged(c api.ImportCounts) map[string]string {
	raw, _ := json.Marshal(c)
	return map[string]string{"acknowledgedCounts": string(raw)}
}

const importHeader = "employeeNumber,firstName,lastName,login,email,department,from,to,fte\n"

func TestA23ImportPreviewsThenSavesAllOrNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, plant, _ := e.tree()
	e2 := "E2"
	existing := e.person("Stara", &e2)
	e.employment(existing.Id, plant.Id, "2026-01-01", nil, full())
	const (
		create = "E1,Jan,Nowy,jan.nowy,jan@example.com,Zakład/Produkcja,2026-01-01,,1/1\n"
		update = "E2,Anna,Zmieniona,,,Zakład,2026-01-01,,0.5\n"
		broken = "E3,Ola,Zła,,,Nieistniejący,2026-01-01,,1/1\n"
	)
	actions := func(p api.ImportPreview) []api.ImportPreviewRowAction {
		var out []api.ImportPreviewRowAction
		for _, r := range p.Rows {
			out = append(out, r.Action)
		}
		return out
	}

	bad := []byte(importHeader + create + update + broken)
	p := into[api.ImportPreview](t, e.upload("/v1/imports/persons?dryRun=true", bad, nil).expect(t, http.StatusOK))
	if !slices.Equal(actions(p), []api.ImportPreviewRowAction{api.Create, api.Update, api.Error}) ||
		p.Counts != (api.ImportCounts{Create: 1, Update: 1, Error: 1}) ||
		!slices.Equal(p.Rows[1].Changes, []string{"lastName", "fte"}) ||
		p.Rows[2].Row != 4 || p.Rows[2].Errors[0] != (api.ImportFieldError{Field: "department", Code: "unknown_department"}) {
		t.Fatalf("preview = %+v", p)
	}
	rejected := into[api.ImportPreview](t, e.upload("/v1/imports/persons", bad, acknowledged(p.Counts)).expect(t, http.StatusUnprocessableEntity))
	if rejected.Counts.Error != 1 {
		t.Fatalf("rejected = %+v", rejected)
	}
	if got := into[api.PersonPage](t, e.call("GET", "/v1/persons?q=Nowy", nil).expect(t, http.StatusOK)).Items; len(got) != 0 {
		t.Fatalf("persons after a rejected import = %+v", got)
	}

	good := []byte(importHeader + create + update)
	p = into[api.ImportPreview](t, e.upload("/v1/imports/persons?dryRun=true", good, map[string]string{"createAccounts": "true"}).
		expect(t, http.StatusOK))
	if p.Counts != (api.ImportCounts{Create: 1, Update: 1}) {
		t.Fatalf("preview = %+v", p)
	}
	e.upload("/v1/imports/persons", good, acknowledged(api.ImportCounts{Create: 2})).expectProblem(t, http.StatusConflict, "import_changed")
	fields := acknowledged(p.Counts)
	fields["createAccounts"] = "true"
	result := into[api.ImportResult](t, e.upload("/v1/imports/persons", good, fields).expect(t, http.StatusOK))
	if result != (api.ImportResult{Created: 1, Updated: 1, AccountsRequested: 1}) {
		t.Fatalf("result = %+v", result)
	}
	created := into[api.PersonPage](t, e.call("GET", "/v1/persons?q=Nowy", nil).expect(t, http.StatusOK)).Items
	if len(created) != 1 || created[0].AccountState != api.PersonAccountStatePending || *created[0].Login != "jan.nowy" {
		t.Fatalf("created = %+v", created)
	}

	again := into[api.ImportResult](t, e.upload("/v1/imports/persons", good, acknowledged(api.ImportCounts{Unchanged: 2})).expect(t, http.StatusOK))
	if again != (api.ImportResult{Unchanged: 2}) {
		t.Fatalf("again = %+v", again)
	}

	xlsx := excelize.NewFile()
	sheet := xlsx.GetSheetName(0)
	jan := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var header []any
	for _, name := range strings.Split(strings.TrimSpace(importHeader), ",") {
		header = append(header, name)
	}
	for i, row := range [][]any{
		header,
		{"E1", "Jan", "Nowy", "jan.nowy", "jan@example.com", "Zakład/Produkcja", jan, "", "1/1"},
		{"E2", "Anna", "Zmieniona", "", "", "Zakład", jan, "", 0.5},
	} {
		cell, _ := excelize.CoordinatesToCellName(1, i+1)
		if err := xlsx.SetSheetRow(sheet, cell, &row); err != nil {
			t.Fatal(err)
		}
	}
	var file bytes.Buffer
	if err := xlsx.Write(&file); err != nil {
		t.Fatal(err)
	}
	p = into[api.ImportPreview](t, e.upload("/v1/imports/persons?dryRun=true", file.Bytes(), nil).expect(t, http.StatusOK))
	if p.Counts != (api.ImportCounts{Unchanged: 2}) {
		t.Fatalf("xlsx preview = %+v", p)
	}

	semicolons := []byte(strings.ReplaceAll(importHeader+update, ",", ";"))
	p = into[api.ImportPreview](t, e.upload("/v1/imports/persons?dryRun=true", semicolons, nil).expect(t, http.StatusOK))
	if p.Counts != (api.ImportCounts{Unchanged: 1}) {
		t.Fatalf("semicolon preview = %+v", p)
	}
	e.upload("/v1/imports/persons?dryRun=true", []byte("firstName\nJan\n"), nil).expectProblem(t, http.StatusBadRequest, "validation")
	e.upload("/v1/imports/persons?dryRun=true", bytes.Repeat([]byte("x"), 5<<20+1), nil).
		expectProblem(t, http.StatusRequestEntityTooLarge, "import_too_large")
	e.login(existing.Id).upload("/v1/imports/persons?dryRun=true", good, nil).expectProblem(t, http.StatusForbidden, "forbidden")
}
