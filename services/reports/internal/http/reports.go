package http

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/Biniszer/clockwise/services/reports/gen/api"
	"github.com/Biniszer/clockwise/services/reports/internal/reports"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
)

func orderFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrEmptyScope):
		problem(w, r, http.StatusUnprocessableEntity, "empty_scope", "", nil)
	case errors.Is(err, store.ErrNotReady):
		problem(w, r, http.StatusConflict, "report_not_ready", "", nil)
	case errors.Is(err, store.ErrTooMany):
		problem(w, r, http.StatusUnprocessableEntity, "too_many_rows",
			fmt.Sprintf("HTML and PDF up to %d rows, XLSX up to %d; use CSV", reports.MaxPrintRows, reports.MaxSheetRows), nil)
	default:
		fail(w, r, err)
	}
}

func (a API) PreviewTemplate(w http.ResponseWriter, r *http.Request) {
	var in api.PreviewInput
	if !decode(w, r, &in) {
		return
	}
	if len(in.PersonIds) == 0 || len(in.PersonIds) > store.MaxPreview {
		badRequest(w, r, fmt.Errorf("preview takes 1 to %d persons", store.MaxPreview))
		return
	}
	def, err := convert[reports.Definition](in.Definition)
	if err != nil {
		badRequest(w, r, err)
		return
	}
	id, err := a.store.Order(r.Context(), actor(r), store.OrderInput{Definition: &def, From: in.From.Time, To: in.To.Time,
		Filters: &reports.Filters{PersonIDs: in.PersonIds}, Preview: true})
	if err != nil {
		orderFail(w, r, err)
		return
	}
	reply(w, http.StatusAccepted, api.Accepted{Id: id})
}

func (a API) OrderReport(w http.ResponseWriter, r *http.Request) {
	var in api.ReportInput
	if !decode(w, r, &in) {
		return
	}
	order := store.OrderInput{TemplateID: &in.TemplateId, From: in.From.Time, To: in.To.Time}
	if in.Filters != nil {
		f, err := convert[reports.Filters](*in.Filters)
		if err != nil {
			badRequest(w, r, err)
			return
		}
		order.Filters = &f
	}
	id, err := a.store.Order(r.Context(), actor(r), order)
	if err != nil {
		orderFail(w, r, err)
		return
	}
	reply(w, http.StatusAccepted, api.Accepted{Id: id})
}

func reportOf(j store.Job) api.Report {
	return api.Report{Id: j.ID, TemplateId: j.TemplateID, TemplateName: j.TemplateName, From: openapi_types.Date{Time: j.From},
		To: openapi_types.Date{Time: j.To}, State: api.State(j.State), Preview: j.Preview, Rows: j.Rows, Error: j.Error,
		OrderedAt: j.OrderedAt, ExpiresAt: j.ExpiresAt}
}

func (a API) ListReports(w http.ResponseWriter, r *http.Request, params api.ListReportsParams) {
	limit := 50
	if params.Limit != nil {
		limit = *params.Limit
	}
	var before *uuid.UUID
	if params.Cursor != nil {
		id, err := uuid.Parse(*params.Cursor)
		if err != nil {
			badRequest(w, r, err)
			return
		}
		before = &id
	}
	jobs, err := a.store.Jobs(r.Context(), actor(r), before, limit+1)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Reports{Items: []api.Report{}}
	for i, j := range jobs {
		if i == limit {
			next := jobs[i-1].ID.String()
			out.NextCursor = &next
			break
		}
		out.Items = append(out.Items, reportOf(j))
	}
	reply(w, http.StatusOK, out)
}

func (a API) GetReport(w http.ResponseWriter, r *http.Request, id api.Id) {
	j, err := a.store.Job(r.Context(), actor(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, reportOf(j))
}

func columnsOf(j store.Job) ([]api.Column, error) {
	return convert[[]api.Column](j.Definition.Columns)
}

func (a API) ReportRows(w http.ResponseWriter, r *http.Request, id api.Id, params api.ReportRowsParams) {
	from, limit := int64(0), int64(100)
	if params.Limit != nil {
		limit = int64(*params.Limit)
	}
	if params.Cursor != nil {
		v, err := strconv.ParseInt(*params.Cursor, 10, 64)
		if err != nil || v < 0 {
			badRequest(w, r, fmt.Errorf("cursor %q", *params.Cursor))
			return
		}
		from = v
	}
	j, rows, err := a.store.Rows(r.Context(), actor(r), id, from, limit)
	if err != nil {
		orderFail(w, r, err)
		return
	}
	columns, err := columnsOf(j)
	if err != nil {
		fail(w, r, err)
		return
	}
	page, err := convert[[]api.Row](rows)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Rows{Columns: columns, Rows: page, Total: *j.Rows}
	if page == nil {
		out.Rows = []api.Row{}
	}
	if next := from + int64(len(rows)); next < *j.Rows {
		cursor := strconv.FormatInt(next, 10)
		out.NextCursor = &cursor
	}
	reply(w, http.StatusOK, out)
}

var contentTypes = map[api.Format]string{
	"csv":  "text/csv; charset=utf-8",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"html": "text/html; charset=utf-8",
	"pdf":  "application/pdf",
}

func (a API) ReportFile(w http.ResponseWriter, r *http.Request, id api.Id, params api.ReportFileParams) {
	contentType, ok := contentTypes[params.Format]
	if !ok {
		badRequest(w, r, fmt.Errorf("format %q", params.Format))
		return
	}
	limits := map[api.Format]int64{api.FormatHtml: reports.MaxPrintRows, api.FormatPdf: reports.MaxPrintRows, api.FormatXlsx: reports.MaxSheetRows}
	limit := limits[params.Format]
	j, body, err := a.store.Table(r.Context(), actor(r), id, limit)
	if err != nil {
		orderFail(w, r, err)
		return
	}
	defer func() { _ = body.Close() }()
	read := func(each func(reports.Row) error) error { return reports.ReadPages(body, each) }
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="report-%s.%s"`, j.ID, params.Format))
	writers := map[api.Format]func(io.Writer) error{
		api.FormatCsv:  func(out io.Writer) error { return reports.WriteCSV(out, j.Definition.Columns, read) },
		api.FormatXlsx: func(out io.Writer) error { return reports.WriteXLSX(out, j.Definition.Columns, read) },
		api.FormatHtml: func(out io.Writer) error { return reports.WriteHTML(out, j.TemplateName, j.Definition.Columns, read) },
		api.FormatPdf:  func(out io.Writer) error { return reports.WritePDF(out, j.TemplateName, j.Definition.Columns, read) },
	}
	write := writers[params.Format]
	if err := write(w); err != nil {
		fail(w, r, err)
	}
}

func (a API) ReportChanges(w http.ResponseWriter, r *http.Request) {
	a.hub.Serve(w, r, []uuid.UUID{actor(r)})
}
