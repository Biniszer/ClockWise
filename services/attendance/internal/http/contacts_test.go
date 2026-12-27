package http

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/services/attendance/gen/api"
	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
)

func TestDeviceContactsFollowKioskRequestsAndBatches(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	root := e.unit(nil)
	quiet, busy := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil), e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	admin, adminJob := e.employee("admin", root)
	e.employee("staff", root)
	role, assignment := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	e.feed(store.TopicRoles, role, &orgv1.Role{Id: role.String(), Name: "r", Permissions: []string{store.PermissionDevices}, Version: 1})
	e.feed(store.TopicRoleAssignment, assignment, &orgv1.RoleAssignment{Id: assignment.String(), EmploymentId: adminJob.String(), PersonId: proto.String(admin.String()),
		RoleId: role.String(), Version: 1, Scope: &orgv1.Scope{Kind: &orgv1.Scope_Organization{Organization: &orgv1.OrganizationScope{}}}})

	e.clock.Store(at(8, 0).UnixNano())
	e.call("GET", "/v1/kiosk/anchor", token(quiet.String()), nil).expect(t, http.StatusOK)
	person, _ := e.employee("worker", root)
	e.submit(busy, e.scan(person, e.badge(person, 1, nil), at(7, 59)))

	path := "/v1/devices/contacts?id=" + quiet.String() + "&id=" + busy.String() + "&id=" + uuid.NewString()
	contacts := func() map[uuid.UUID]api.DeviceContact {
		t.Helper()
		got := into[api.DeviceContacts](t, e.call("GET", path, token("admin"), nil).expect(t, http.StatusOK))
		if got.SilenceHours != store.DefaultSilenceHours || len(got.Items) != 2 {
			t.Fatalf("contacts = %+v", got)
		}
		out := map[uuid.UUID]api.DeviceContact{}
		for _, c := range got.Items {
			out[c.DeviceId] = c
		}
		return out
	}
	got := contacts()
	if !got[quiet].LastContactAt.Equal(at(8, 0)) || got[quiet].LastBatchAt != nil || got[busy].LastBatchAt == nil || !got[busy].LastBatchAt.Equal(at(8, 0)) {
		t.Fatalf("contacts = %+v", got)
	}

	e.clock.Store(at(8, 0).Add(30 * time.Second).UnixNano())
	e.call("GET", "/v1/kiosk/config", token(quiet.String()), nil).expect(t, http.StatusOK)
	if c := contacts()[quiet]; !c.LastContactAt.Equal(at(8, 0)) {
		t.Fatalf("written within a minute: %v", c.LastContactAt)
	}
	e.clock.Store(at(8, 2).UnixNano())
	e.call("GET", "/v1/kiosk/anchor", token(quiet.String()), nil).expect(t, http.StatusOK)
	if c := contacts()[quiet]; !c.LastContactAt.Equal(at(8, 2)) {
		t.Fatalf("not written after a minute: %v", c.LastContactAt)
	}

	e.call("GET", path, token("staff"), nil).expect(t, http.StatusForbidden, "forbidden")
	e.call("GET", "/v1/devices/contacts", token("admin"), nil).expect(t, http.StatusBadRequest)
}
