package http

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/services/attendance/gen/api"
	"github.com/Biniszer/clockwise/services/attendance/internal/attendance"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
)

type API struct {
	store *store.Store
	now   func() time.Time
}

var _ api.ServerInterface = API{}

func problem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	p := api.Problem{
		Type: "about:blank", Title: http.StatusText(status), Status: status, Code: code,
		TraceId: trace.SpanContextFromContext(r.Context()).TraceID().String(),
	}
	if detail != "" {
		p.Detail = &detail
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func badRequest(w http.ResponseWriter, r *http.Request, err error) {
	problem(w, r, http.StatusBadRequest, "validation", err.Error())
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrUnknownDevice):
		problem(w, r, http.StatusForbidden, "unknown_device", "")
	case errors.Is(err, store.ErrDeviceBlocked):
		problem(w, r, http.StatusForbidden, "device_blocked", "")
	default:
		slog.ErrorContext(r.Context(), "request failed", "error", err)
		problem(w, r, http.StatusInternalServerError, "internal", "")
	}
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (a API) device(w http.ResponseWriter, r *http.Request) (store.Device, bool) {
	id, _ := auth.Person(r.Context())
	d, err := a.store.KioskDevice(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return store.Device{}, false
	}
	if err := a.store.TouchDevice(r.Context(), id, false); err != nil {
		slog.WarnContext(r.Context(), "device contact not recorded", "device", id, "error", err)
	}
	return d, true
}

func (a API) GetAnchor(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.device(w, r); !ok {
		return
	}
	reply(w, http.StatusOK, api.Anchor{ServerTime: a.now().UTC()})
}

func (a API) GetKioskConfig(w http.ResponseWriter, r *http.Request) {
	device, ok := a.device(w, r)
	if !ok {
		return
	}
	keys, revoked, err := a.store.KioskConfig(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.KioskConfig{Name: device.Name, Keys: make([]api.KioskKey, 0, len(keys)), RevokedBadges: make([]api.RevokedBadge, 0, len(revoked))}
	for _, k := range keys {
		out.Keys = append(out.Keys, api.KioskKey{Id: k.ID, PublicKey: k.PublicKey})
	}
	for _, b := range revoked {
		out.RevokedBadges = append(out.RevokedBadges, api.RevokedBadge{Id: b.ID, RevokedFrom: b.RevokedFrom})
	}
	reply(w, http.StatusOK, out)
}

const maxBatch = 1000

func (a API) SubmitKioskEvents(w http.ResponseWriter, r *http.Request) {
	device, ok := a.device(w, r)
	if !ok {
		return
	}
	var in api.KioskBatch
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		badRequest(w, r, err)
		return
	}
	if len(in.Events) > maxBatch {
		problem(w, r, http.StatusBadRequest, "validation", "at most 1000 events per batch")
		return
	}
	batch := make([]store.KioskEvent, 0, len(in.Events))
	for _, e := range in.Events {
		kind, err := attendance.ParseKind(string(e.Kind))
		if err != nil || e.Id == uuid.Nil {
			problem(w, r, http.StatusBadRequest, "validation", "every event needs an id and a known kind")
			return
		}
		batch = append(batch, store.KioskEvent{ID: e.Id, QR: e.Qr, Kind: kind, At: e.At, DeviceTime: e.DeviceTime, UncertainTime: e.UncertainTime})
	}
	results, err := a.store.SubmitKiosk(r.Context(), device, batch)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.store.TouchDevice(r.Context(), device.ID, true); err != nil {
		slog.WarnContext(r.Context(), "device batch not recorded", "device", device.ID, "error", err)
	}
	out := api.KioskBatchResult{Results: make([]api.KioskEventResult, 0, len(results))}
	for _, res := range results {
		item := api.KioskEventResult{Id: res.ID, Status: api.KioskEventResultStatus(res.Status)}
		if res.Reason != "" {
			reason := api.KioskEventResultReason(res.Reason)
			item.Reason = &reason
		}
		out.Results = append(out.Results, item)
	}
	reply(w, http.StatusOK, out)
}

func (a API) RecordOwnEvent(w http.ResponseWriter, r *http.Request) {
	person, _ := auth.Person(r.Context())
	var in api.OwnEvent
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		badRequest(w, r, err)
		return
	}
	kind, err := attendance.ParseKind(string(in.Kind))
	source := attendance.Source(in.Source)
	if err != nil || source != attendance.SourceMobile && source != attendance.SourceWeb {
		problem(w, r, http.StatusBadRequest, "validation", "known kind and source mobile or web required")
		return
	}
	ev, err := a.store.RecordOwn(r.Context(), person, kind, source, in.Remote)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, api.AttendanceEvent{
		Id: ev.ID, PersonId: ev.PersonID, Kind: api.Kind(ev.Kind), At: ev.At, ReceivedAt: ev.ReceivedAt,
		Source: api.AttendanceEventSource(ev.Source), Remote: ev.Remote, Flags: ev.Flags, Version: ev.Version,
	})
}

func (a API) ListAnomalies(w http.ResponseWriter, r *http.Request, params api.ListAnomaliesParams) {
	person, _ := auth.Person(r.Context())
	limit := 100
	if params.Limit != nil {
		limit = *params.Limit
	}
	if params.To.Before(params.From.Time) {
		problem(w, r, http.StatusBadRequest, "validation", "to before from")
		return
	}
	var after *store.Anomaly
	if params.Cursor != nil {
		at, id, ok := strings.Cut(*params.Cursor, "_")
		t, terr := time.Parse(time.RFC3339Nano, at)
		u, uerr := uuid.Parse(id)
		if !ok || terr != nil || uerr != nil {
			problem(w, r, http.StatusBadRequest, "validation", "invalid cursor")
			return
		}
		after = &store.Anomaly{At: t, Event: u}
	}
	found, err := a.store.Anomalies(r.Context(), person, params.From.Time, params.To.AddDate(0, 0, 1), after, limit+1)
	if errors.Is(err, store.ErrForbidden) {
		problem(w, r, http.StatusForbidden, "forbidden", "")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "anomalies", "error", err)
		problem(w, r, http.StatusInternalServerError, "internal", "")
		return
	}
	out := api.Anomalies{Items: []api.Anomaly{}}
	for i, x := range found {
		if i == limit {
			last := found[i-1]
			next := last.At.UTC().Format(time.RFC3339Nano) + "_" + last.Event.String()
			out.NextCursor = &next
			break
		}
		out.Items = append(out.Items, api.Anomaly{EventId: x.Event, PersonId: x.Person, FirstName: x.FirstName, LastName: x.LastName,
			Kind: api.Kind(x.Kind), At: x.At, DeviceId: x.Device})
	}
	reply(w, http.StatusOK, out)
}

func (a API) ListDeviceContacts(w http.ResponseWriter, r *http.Request, params api.ListDeviceContactsParams) {
	actor, _ := auth.Person(r.Context())
	if len(params.Id) == 0 || len(params.Id) > 500 {
		problem(w, r, http.StatusBadRequest, "validation", "1 to 500 device ids")
		return
	}
	found, err := a.store.DeviceContacts(r.Context(), actor, params.Id)
	if errors.Is(err, store.ErrForbidden) {
		problem(w, r, http.StatusForbidden, "forbidden", "")
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.DeviceContacts{SilenceHours: a.store.SilenceHours, Items: make([]api.DeviceContact, 0, len(found))}
	for _, c := range found {
		out.Items = append(out.Items, api.DeviceContact{DeviceId: c.Device, LastContactAt: c.LastSeen, LastBatchAt: c.LastBatch})
	}
	reply(w, http.StatusOK, out)
}
