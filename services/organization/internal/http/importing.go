package http

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

const formOverhead = 64 << 10

func (a API) ImportPersons(w http.ResponseWriter, r *http.Request, params api.ImportPersonsParams) {
	for _, p := range []string{"person.manage", "employment.manage"} {
		if err := a.organizationWide(r, p); err != nil {
			fail(w, r, err)
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, organization.ImportMaxBytes+formOverhead)
	file, header, err := r.FormFile("file")
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		fail(w, r, organization.ErrImportTooLarge)
		return
	case err != nil:
		badRequest(w, r, errors.New("multipart field file is required"))
		return
	}
	defer func() { _ = file.Close() }()
	if header.Size > organization.ImportMaxBytes {
		fail(w, r, organization.ErrImportTooLarge)
		return
	}
	opt := store.ImportOptions{Apply: params.DryRun == nil || !*params.DryRun}
	if v := r.FormValue("createAccounts"); v != "" {
		if opt.CreateAccounts, err = strconv.ParseBool(v); err != nil {
			badRequest(w, r, errors.New("createAccounts must be true or false"))
			return
		}
	}
	if opt.Apply {
		if err := json.Unmarshal([]byte(r.FormValue("acknowledgedCounts")), &opt.Acknowledged); err != nil {
			badRequest(w, r, errors.New("acknowledgedCounts (JSON counts of the preview) is required to import"))
			return
		}
	}
	records, err := readSheet(file)
	if err != nil {
		badRequest(w, r, err)
		return
	}
	rows, err := organization.ParseImport(records)
	if err != nil {
		fail(w, r, err)
		return
	}
	out, err := a.store.Import(r.Context(), rows, opt)
	if err != nil {
		fail(w, r, err)
		return
	}
	switch {
	case !opt.Apply:
		reply(w, http.StatusOK, 0, preview(out))
	case out.Counts.Error > 0:
		reply(w, http.StatusUnprocessableEntity, 0, preview(out))
	default:
		accounts := make([]api.PersonLogin, 0, len(out.Accounts))
		for _, x := range out.Accounts {
			accounts = append(accounts, api.PersonLogin{PersonId: x.PersonID, Login: x.Login, Email: x.Email.Ptr()})
		}
		reply(w, http.StatusOK, 0, api.ImportResult{
			Created: out.Counts.Create, Updated: out.Counts.Update, Unchanged: out.Counts.Unchanged, Accounts: accounts,
		})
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
		p.Rows = append(p.Rows, api.ImportPreviewRow{
			Row: row.Row, EmployeeNumber: row.EmployeeNumber, Action: api.ImportPreviewRowAction(row.Action),
			Changes: append([]string{}, row.Changes...), Errors: errs,
		})
	}
	return p
}

func readSheet(file io.Reader) ([][]string, error) {
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
		return readXLSX(raw)
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	if first, _, _ := bytes.Cut(raw, []byte("\n")); bytes.Count(first, []byte(";")) > bytes.Count(first, []byte(",")) {
		reader.Comma = ';'
	}
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		return nil, errors.New("the file is neither XLSX nor valid CSV: " + err.Error())
	}
	return records, nil
}

func readXLSX(raw []byte) ([][]string, error) {
	f, err := excelize.OpenReader(bytes.NewReader(raw), excelize.Options{RawCellValue: true, UnzipSizeLimit: 64 << 20})
	if err != nil {
		return nil, errors.New("invalid XLSX file: " + err.Error())
	}
	defer func() { _ = f.Close() }()
	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, errors.New("the XLSX file has no sheets")
	}
	records, err := f.GetRows(sheets[0])
	if err != nil {
		return nil, errors.New("invalid XLSX sheet: " + err.Error())
	}
	if len(records) == 0 {
		return records, nil
	}
	for i, name := range records[0] {
		if name != "from" && name != "to" {
			continue
		}
		for _, rec := range records[1:] {
			if i >= len(rec) {
				continue
			}
			if serial, err := strconv.ParseFloat(rec[i], 64); err == nil {
				if t, err := excelize.ExcelDateToTime(serial, false); err == nil {
					rec[i] = t.Format(time.DateOnly)
				}
			}
		}
	}
	return records, nil
}
