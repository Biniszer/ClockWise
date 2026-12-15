package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"go.opentelemetry.io/otel/trace"

	"github.com/Biniszer/clockwise/services/reports/gen/api"
	"github.com/Biniszer/clockwise/services/reports/internal/reports"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
)

func exportFail(w http.ResponseWriter, r *http.Request, err error) {
	var blocked *store.ExportBlockedError
	var unchanged *store.NothingChangedError
	switch {
	case errors.As(err, &blocked):
		p := api.ExportBlocked{Type: "about:blank", Title: http.StatusText(http.StatusUnprocessableEntity),
			Status: http.StatusUnprocessableEntity, Code: "export_blocked", Items: []api.BlockedItem{},
			TraceId: trace.SpanContextFromContext(r.Context()).TraceID().String()}
		for _, it := range blocked.Items {
			p.Items = append(p.Items, api.BlockedItem{EmploymentId: it.Employment, PersonId: it.Person, Reason: api.BlockReason(it.Reason)})
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(p)
	case errors.As(err, &unchanged):
		problem(w, r, http.StatusConflict, "nothing_changed", "export "+unchanged.Previous.String()+" already has these closings", nil)
	case errors.Is(err, store.ErrBusy):
		w.Header().Set("Retry-After", "5")
		problem(w, r, http.StatusServiceUnavailable, "export_busy", fmt.Sprintf("at most %d exports at once", store.MaxExports), nil)
	case errors.Is(err, store.ErrEmptyScope):
		problem(w, r, http.StatusUnprocessableEntity, "empty_scope", "", nil)
	default:
		fail(w, r, err)
	}
}

func exportTemplateOut(w http.ResponseWriter, r *http.Request, status int, t store.ExportTemplate) {
	def, err := convert[api.ExportDefinition](t.Definition)
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(t.Version))
	reply(w, status, api.ExportTemplate{Id: t.ID, Name: t.Name, Definition: def, Version: t.Version})
}

func exportTemplateIn(w http.ResponseWriter, r *http.Request) (store.ExportTemplateInput, bool) {
	var in api.ExportTemplateInput
	if !decode(w, r, &in) {
		return store.ExportTemplateInput{}, false
	}
	def, err := convert[reports.ExportDefinition](in.Definition)
	if err != nil {
		badRequest(w, r, err)
		return store.ExportTemplateInput{}, false
	}
	return store.ExportTemplateInput{Name: in.Name, Definition: def}, true
}

func (a API) ListExportTemplates(w http.ResponseWriter, r *http.Request) {
	ts, err := a.store.ExportTemplates(r.Context(), actor(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.ExportTemplates{Items: []api.ExportTemplate{}}
	for _, t := range ts {
		def, err := convert[api.ExportDefinition](t.Definition)
		if err != nil {
			fail(w, r, err)
			return
		}
		out.Items = append(out.Items, api.ExportTemplate{Id: t.ID, Name: t.Name, Definition: def, Version: t.Version})
	}
	reply(w, http.StatusOK, out)
}

func (a API) CreateExportTemplate(w http.ResponseWriter, r *http.Request) {
	in, ok := exportTemplateIn(w, r)
	if !ok {
		return
	}
	t, err := a.store.SaveExportTemplate(r.Context(), actor(r), nil, 0, in)
	if err != nil {
		fail(w, r, err)
		return
	}
	exportTemplateOut(w, r, http.StatusCreated, t)
}

func (a API) GetExportTemplate(w http.ResponseWriter, r *http.Request, id api.Id) {
	t, err := a.store.ExportTemplate(r.Context(), actor(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	exportTemplateOut(w, r, http.StatusOK, t)
}

func (a API) UpdateExportTemplate(w http.ResponseWriter, r *http.Request, id api.Id, params api.UpdateExportTemplateParams) {
	version, ok := expected(w, r, params.IfMatch)
	if !ok {
		return
	}
	in, ok := exportTemplateIn(w, r)
	if !ok {
		return
	}
	t, err := a.store.SaveExportTemplate(r.Context(), actor(r), &id, version, in)
	if err != nil {
		fail(w, r, err)
		return
	}
	exportTemplateOut(w, r, http.StatusOK, t)
}

func (a API) DeleteExportTemplate(w http.ResponseWriter, r *http.Request, id api.Id, params api.DeleteExportTemplateParams) {
	version, ok := expected(w, r, params.IfMatch)
	if !ok {
		return
	}
	if err := a.store.DeleteExportTemplate(r.Context(), actor(r), id, version); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func exportOut(x store.Export) (api.Export, error) {
	f, err := convert[api.Filters](x.Filters)
	if err != nil {
		return api.Export{}, err
	}
	return api.Export{Id: x.ID, TemplateId: x.TemplateID, TemplateName: x.TemplateName, PeriodContaining: openapi_types.Date{Time: x.PeriodContaining},
		Filters: &f, AuthorId: x.Author, CreatedAt: x.CreatedAt, Items: x.Items, Corrects: x.Corrects}, nil
}

func (a API) RunExport(w http.ResponseWriter, r *http.Request) {
	var in api.ExportInput
	if !decode(w, r, &in) {
		return
	}
	run := store.ExportInput{TemplateID: in.TemplateId, PeriodContaining: in.PeriodContaining.Time,
		Filters: reports.Filters{Departments: []reports.DepartmentFilter{}, PersonIDs: []uuid.UUID{}, EmploymentIDs: []uuid.UUID{}}}
	if in.Filters != nil {
		f, err := convert[reports.Filters](*in.Filters)
		if err != nil {
			badRequest(w, r, err)
			return
		}
		run.Filters = f
	}
	x, err := a.store.RunExport(r.Context(), actor(r), run)
	if err != nil {
		exportFail(w, r, err)
		return
	}
	out, err := exportOut(x)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, out)
}

func (a API) GetExport(w http.ResponseWriter, r *http.Request, id api.Id) {
	x, err := a.store.Export(r.Context(), actor(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	out, err := exportOut(x)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, out)
}

func (a API) ListExports(w http.ResponseWriter, r *http.Request, params api.ListExportsParams) {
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
	xs, err := a.store.Exports(r.Context(), actor(r), before, limit+1)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Exports{Items: []api.Export{}}
	for i, x := range xs {
		if i == limit {
			next := xs[i-1].ID.String()
			out.NextCursor = &next
			break
		}
		e, err := exportOut(x)
		if err != nil {
			fail(w, r, err)
			return
		}
		out.Items = append(out.Items, e)
	}
	reply(w, http.StatusOK, out)
}

func (a API) ExportFile(w http.ResponseWriter, r *http.Request, id api.Id) {
	x, body, err := a.store.ExportFile(r.Context(), actor(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	defer func() { _ = body.Close() }()
	contentType := "text/csv; charset=utf-8"
	if x.Definition.Format == "xml" {
		contentType = "application/xml"
	}
	name := "export-" + x.ID.String()
	if x.Corrects != nil {
		name += "-korekta-" + x.Corrects.String()
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.%s"`, name, x.Definition.Format))
	_, _ = io.Copy(w, body)
}
