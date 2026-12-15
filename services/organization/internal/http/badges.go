package http

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/badgepdf"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

const (
	manageBadges  = "badge.manage"
	manageDevices = "device.manage"
)

func toBadge(b store.IssuedBadge) api.Badge {
	out := api.Badge{
		Id: b.ID, PersonId: b.PersonID, Carrier: api.BadgeCarrier(b.Carrier), KeyId: b.KeyID,
		IssuedAt: b.IssuedAt, RevokedFrom: b.RevokedFrom, Version: b.Version,
	}
	if b.QR != "" {
		out.Qr = &b.QR
	}
	return out
}

func (a API) IssueBadge(w http.ResponseWriter, r *http.Request, id api.Id) {
	var in api.BadgeIssue
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	carrier, err := organization.ParseCarrier(string(in.Carrier))
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.person(r, id, false, manageBadges); err != nil {
		fail(w, r, err)
		return
	}
	b, err := a.store.IssueBadge(r.Context(), id, carrier)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, b.Version, toBadge(b))
}

func (a API) ListBadges(w http.ResponseWriter, r *http.Request, id api.Id) {
	if err := a.person(r, id, false, manageBadges); err != nil {
		fail(w, r, err)
		return
	}
	list, err := a.store.Badges(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.BadgeList{Items: make([]api.Badge, 0, len(list))}
	for _, b := range list {
		out.Items = append(out.Items, toBadge(b))
	}
	reply(w, http.StatusOK, 0, out)
}

func (a API) RevokeBadge(w http.ResponseWriter, r *http.Request, id api.Id, params api.RevokeBadgeParams) {
	var in api.BadgeRevoke
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	current, err := a.store.GetBadge(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := a.person(r, current.PersonID, false, manageBadges); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(params.IfMatch)
	if err != nil {
		fail(w, r, err)
		return
	}
	b, err := a.store.RevokeBadge(r.Context(), id, version, in.From)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, b.Version, toBadge(store.IssuedBadge{Badge: b}))
}

func (a API) GetPhoneBadge(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.Person(r.Context())
	if !ok {
		fail(w, r, errForbidden)
		return
	}
	b, created, err := a.store.PhoneBadge(r.Context(), actor)
	if err != nil {
		fail(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	reply(w, status, b.Version, toBadge(b))
}

func (a API) ReplacePhoneBadge(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.Person(r.Context())
	if !ok {
		fail(w, r, errForbidden)
		return
	}
	b, err := a.store.IssueBadge(r.Context(), actor, organization.CarrierPhone)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, b.Version, toBadge(b))
}

func toDevice(d organization.Device) api.Device {
	out := api.Device{Id: d.ID, Name: d.Name, Status: api.DeviceStatus(d.Status), RetiringFrom: d.RetiringFrom, RetiringUntil: d.RetiringUntil, Version: d.Version}
	if d.Subject != "" {
		out.Subject = &d.Subject
	}
	return out
}

func (a API) CreateDevice(w http.ResponseWriter, r *http.Request) {
	if err := a.organizationWide(r, manageDevices); err != nil {
		fail(w, r, err)
		return
	}
	var in api.NameChange
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	d, err := a.store.CreateDevice(r.Context(), in.Name)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, d.Version, toDevice(d))
}

func (a API) ListDevices(w http.ResponseWriter, r *http.Request, params api.ListDevicesParams) {
	if err := a.organizationWide(r, manageDevices); err != nil {
		fail(w, r, err)
		return
	}
	pg, err := page(params.Limit, params.Cursor)
	if err != nil {
		fail(w, r, err)
		return
	}
	list, cursor, err := a.store.ListDevices(r.Context(), pg)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.DevicePage{Items: make([]api.Device, 0, len(list)), NextCursor: nextCursor(cursor)}
	for _, d := range list {
		out.Items = append(out.Items, toDevice(d))
	}
	reply(w, http.StatusOK, 0, out)
}

func (a API) GetDevice(w http.ResponseWriter, r *http.Request, id api.Id) {
	if err := a.organizationWide(r, manageDevices); err != nil {
		fail(w, r, err)
		return
	}
	d, err := a.store.GetDevice(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, d.Version, toDevice(d))
}

func (a API) updateDevice(w http.ResponseWriter, r *http.Request, id api.Id, header *string, change func(*organization.Device, time.Time) error) {
	if err := a.organizationWide(r, manageDevices); err != nil {
		fail(w, r, err)
		return
	}
	version, err := ifMatch(header)
	if err != nil {
		fail(w, r, err)
		return
	}
	d, err := a.store.UpdateDevice(r.Context(), id, version, change)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, d.Version, toDevice(d))
}

func (a API) SetDeviceName(w http.ResponseWriter, r *http.Request, id api.Id, params api.SetDeviceNameParams) {
	var in api.NameChange
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	a.updateDevice(w, r, id, params.IfMatch, func(d *organization.Device, _ time.Time) error { return d.Rename(in.Name) })
}

func (a API) RetireDevice(w http.ResponseWriter, r *http.Request, id api.Id, params api.RetireDeviceParams) {
	var in api.DeviceRetire
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	a.updateDevice(w, r, id, params.IfMatch, func(d *organization.Device, now time.Time) error {
		until := now.Add(organization.DefaultRetirementDuration)
		if in.Until != nil {
			until = *in.Until
		}
		return d.Retire(until, now)
	})
}

func (a API) BlockDevice(w http.ResponseWriter, r *http.Request, id api.Id, params api.BlockDeviceParams) {
	a.updateDevice(w, r, id, params.IfMatch, func(d *organization.Device, _ time.Time) error { return d.Block() })
}

func (a API) PrintBadges(w http.ResponseWriter, r *http.Request) {
	var in api.BadgePrint
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	var persons []uuid.UUID
	if in.PersonIds != nil {
		persons = *in.PersonIds
	}
	switch {
	case (in.PersonIds == nil) == (in.DepartmentId == nil):
		badRequest(w, r, errors.New("exactly one of personIds and departmentId is required"))
		return
	case in.DepartmentId != nil:
		var err error
		if persons, err = a.store.PersonsOfDepartment(r.Context(), *in.DepartmentId, in.IncludeSubtree != nil && *in.IncludeSubtree); err != nil {
			fail(w, r, err)
			return
		}
	}
	if len(persons) > badgepdf.MaxCards {
		problem(w, r, http.StatusRequestEntityTooLarge, "too_many_badges", fmt.Sprintf("at most %d cards", badgepdf.MaxCards))
		return
	}
	for _, id := range persons {
		if err := a.person(r, id, false, manageBadges); err != nil {
			fail(w, r, err)
			return
		}
	}
	cards, skipped, err := a.store.BadgeCards(r.Context(), persons)
	if err != nil {
		fail(w, r, err)
		return
	}
	if len(cards) == 0 {
		problem(w, r, http.StatusUnprocessableEntity, "no_badges", "none of the persons has a valid plastic badge")
		return
	}
	pdf, err := badgepdf.Render(cards, badgepdf.Layout(in.Layout))
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("X-Badges-Skipped", strconv.Itoa(skipped))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pdf)
}

func (a API) ListBadgeKeys(w http.ResponseWriter, r *http.Request) {
	acc, err := a.access(r)
	if err == nil {
		err = allow(acc.Anywhere(manageBadges))
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	keys, err := a.store.BadgeKeys(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.BadgeKeyList{Items: make([]api.BadgeKey, 0, len(keys))}
	for _, k := range keys {
		out.Items = append(out.Items, api.BadgeKey{Id: k.ID, Status: api.BadgeKeyStatus(k.Status), ValidBadges: int(k.ValidBadges)})
	}
	reply(w, http.StatusOK, 0, out)
}
