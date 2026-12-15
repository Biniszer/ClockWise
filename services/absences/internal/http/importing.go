package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Biniszer/clockwise/libs/go/infra/sheet"
	"github.com/Biniszer/clockwise/services/absences/gen/api"
	"github.com/Biniszer/clockwise/services/absences/internal/absences"
	"github.com/Biniszer/clockwise/services/absences/internal/store"
)

const formOverhead = 64 << 10

func (a API) ImportEntitlements(w http.ResponseWriter, r *http.Request, params api.ImportEntitlementsParams) {
	tooLarge := func() {
		problem(w, r, http.StatusRequestEntityTooLarge, "import_too_large",
			fmt.Sprintf("at most %d rows and %d MiB", absences.ImportMaxRows, absences.ImportMaxBytes>>20))
	}
	r.Body = http.MaxBytesReader(w, r.Body, absences.ImportMaxBytes+formOverhead)
	file, header, err := r.FormFile("file")
	var limit *http.MaxBytesError
	switch {
	case errors.As(err, &limit):
		tooLarge()
		return
	case err != nil:
		badRequest(w, r, errors.New("multipart field file is required"))
		return
	}
	defer func() { _ = file.Close() }()
	if header.Size > absences.ImportMaxBytes {
		tooLarge()
		return
	}
	apply := params.DryRun == nil || !*params.DryRun
	var acknowledged store.ImportCounts
	if apply {
		if err := json.Unmarshal([]byte(r.FormValue("acknowledgedCounts")), &acknowledged); err != nil {
			badRequest(w, r, errors.New("acknowledgedCounts (JSON counts of the preview) is required to import"))
			return
		}
	}
	records, err := sheet.Read(file, "employmentFrom")
	if err != nil {
		badRequest(w, r, err)
		return
	}
	rows, err := absences.ParseEntitlementImport(records)
	if errors.Is(err, absences.ErrImportTooLarge) {
		tooLarge()
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	out, err := a.store.ImportEntitlements(r.Context(), actor(r), rows, apply, acknowledged)
	switch {
	case errors.Is(err, store.ErrImportChanged):
		problem(w, r, http.StatusConflict, "import_changed", "the counts differ from the acknowledged preview")
	case err != nil:
		fail(w, r, err)
	case !apply:
		reply(w, http.StatusOK, preview(out))
	case out.Counts.Error > 0:
		reply(w, http.StatusUnprocessableEntity, preview(out))
	default:
		reply(w, http.StatusOK, api.ImportResult{Created: out.Counts.Create, Updated: out.Counts.Update, Unchanged: out.Counts.Unchanged})
	}
}

func preview(out store.ImportOutcome) api.ImportPreview {
	p := api.ImportPreview{Rows: make([]api.ImportPreviewRow, 0, len(out.Rows)), Counts: api.ImportCounts{
		Create: out.Counts.Create, Update: out.Counts.Update, Unchanged: out.Counts.Unchanged, Error: out.Counts.Error,
	}}
	for _, row := range out.Rows {
		errs := make([]api.ImportFieldError, 0, len(row.Errors))
		for _, e := range row.Errors {
			errs = append(errs, api.ImportFieldError{Field: e.Field, Code: e.Code})
		}
		p.Rows = append(p.Rows, api.ImportPreviewRow{Row: row.Row, EmployeeNumber: row.EmployeeNumber,
			Action: api.ImportPreviewRowAction(row.Action), Changes: append([]string{}, row.Changes...), Errors: errs})
	}
	return p
}
