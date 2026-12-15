package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/reports/gen/api"
	"github.com/Biniszer/clockwise/services/reports/internal/reports"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
)

type API struct {
	store *store.Store
	hub   *push.Hub
}

var _ api.ServerInterface = API{}

func problem(w http.ResponseWriter, r *http.Request, status int, code, detail string, extra func(*api.Problem)) {
	p := api.Problem{Type: "about:blank", Title: http.StatusText(status), Status: status, Code: code,
		TraceId: trace.SpanContextFromContext(r.Context()).TraceID().String()}
	if detail != "" {
		p.Detail = &detail
	}
	if extra != nil {
		extra(&p)
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func badRequest(w http.ResponseWriter, r *http.Request, err error) {
	problem(w, r, http.StatusBadRequest, "validation", err.Error(), nil)
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	var expression *reports.ExpressionError
	var invalid *reports.InvalidError
	switch {
	case errors.As(err, &expression):
		problem(w, r, http.StatusBadRequest, "invalid_expression", expression.Message, func(p *api.Problem) {
			p.Position, p.ColumnId = &expression.Position, &expression.Column
		})
	case errors.As(err, &invalid):
		problem(w, r, http.StatusBadRequest, invalid.Code, invalid.Detail, func(p *api.Problem) {
			if invalid.Column != "" {
				p.ColumnId = &invalid.Column
			}
		})
	case errors.Is(err, store.ErrForbidden):
		problem(w, r, http.StatusForbidden, "forbidden", "", nil)
	case errors.Is(err, store.ErrNotFound):
		problem(w, r, http.StatusNotFound, "not_found", "", nil)
	case errors.Is(err, store.ErrStaleVersion):
		problem(w, r, http.StatusPreconditionFailed, "stale_version", "", nil)
	default:
		slog.ErrorContext(r.Context(), "request failed", "error", err)
		problem(w, r, http.StatusInternalServerError, "internal", "", nil)
	}
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		badRequest(w, r, err)
		return false
	}
	return true
}

func actor(r *http.Request) uuid.UUID {
	id, _ := auth.Person(r.Context())
	return id
}

func convert[T any](from any) (T, error) {
	var out T
	raw, err := json.Marshal(from)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

func etag(version int64) string { return `"` + strconv.FormatInt(version, 10) + `"` }

func expected(w http.ResponseWriter, r *http.Request, header *string) (int64, bool) {
	if header == nil {
		problem(w, r, http.StatusPreconditionRequired, "if_match_required", "", nil)
		return 0, false
	}
	v, err := strconv.ParseInt(strings.Trim(*header, `"`), 10, 64)
	if err != nil {
		problem(w, r, http.StatusPreconditionFailed, "stale_version", "", nil)
		return 0, false
	}
	return v, true
}

func templateOut(w http.ResponseWriter, r *http.Request, status int, t store.Template) {
	def, err := convert[api.Definition](t.Definition)
	if err != nil {
		fail(w, r, fmt.Errorf("encode definition: %w", err))
		return
	}
	w.Header().Set("ETag", etag(t.Version))
	reply(w, status, api.Template{Id: t.ID, OwnerId: t.Owner, Name: t.Name, Shared: t.Shared, Definition: def, Version: t.Version})
}

func templateIn(w http.ResponseWriter, r *http.Request) (store.TemplateInput, bool) {
	var in api.TemplateInput
	if !decode(w, r, &in) {
		return store.TemplateInput{}, false
	}
	def, err := convert[reports.Definition](in.Definition)
	if err != nil {
		badRequest(w, r, err)
		return store.TemplateInput{}, false
	}
	return store.TemplateInput{Name: in.Name, Shared: in.Shared, Definition: def}, true
}

func (a API) ListTemplates(w http.ResponseWriter, r *http.Request) {
	ts, err := a.store.Templates(r.Context(), actor(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.Templates{Items: []api.Template{}}
	for _, t := range ts {
		def, err := convert[api.Definition](t.Definition)
		if err != nil {
			fail(w, r, err)
			return
		}
		out.Items = append(out.Items, api.Template{Id: t.ID, OwnerId: t.Owner, Name: t.Name, Shared: t.Shared, Definition: def, Version: t.Version})
	}
	reply(w, http.StatusOK, out)
}

func (a API) CreateTemplate(w http.ResponseWriter, r *http.Request) {
	in, ok := templateIn(w, r)
	if !ok {
		return
	}
	t, err := a.store.CreateTemplate(r.Context(), actor(r), in)
	if err != nil {
		fail(w, r, err)
		return
	}
	templateOut(w, r, http.StatusCreated, t)
}

func (a API) GetTemplate(w http.ResponseWriter, r *http.Request, id api.Id) {
	t, err := a.store.Template(r.Context(), actor(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	templateOut(w, r, http.StatusOK, t)
}

func (a API) UpdateTemplate(w http.ResponseWriter, r *http.Request, id api.Id, params api.UpdateTemplateParams) {
	version, ok := expected(w, r, params.IfMatch)
	if !ok {
		return
	}
	in, ok := templateIn(w, r)
	if !ok {
		return
	}
	t, err := a.store.UpdateTemplate(r.Context(), actor(r), id, version, in)
	if err != nil {
		fail(w, r, err)
		return
	}
	templateOut(w, r, http.StatusOK, t)
}

func (a API) DeleteTemplate(w http.ResponseWriter, r *http.Request, id api.Id, params api.DeleteTemplateParams) {
	version, ok := expected(w, r, params.IfMatch)
	if !ok {
		return
	}
	if err := a.store.DeleteTemplate(r.Context(), actor(r), id, version); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
