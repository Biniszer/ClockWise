package http

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/absences/gen/api"
	wtv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/worktime/v1"
	"github.com/Biniszer/clockwise/services/absences/internal/store"
)

var overtimePickup = uuid.MustParse("a65e0000-0000-4000-8000-000000000013")

func TestT25PickupOverTheBankCopyIsAcceptedWithAWarning(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	anna := e.person("anna")
	a := e.employment(anna, e.a, nil)
	e.feed(store.TopicTimeBank, a, &wtv1.TimeBank{EmploymentId: a.String(), PersonId: anna.String(), BalanceMinutes: 120,
		AsOf: pdate(2026, 6, 1), Version: 1})
	body := ask(a, overtimePickup, "2026-06-03", "2026-06-03")
	body["startTime"], body["endTime"] = "08:00", "12:00"
	res := into[api.AbsenceResult](t, e.request(token("anna"), body).expect(t, http.StatusCreated))
	var short *int
	for _, w := range res.Warnings {
		if w.Code == api.TimeBankExceeded {
			short = w.Minutes
		}
	}
	if short == nil || *short != 120 || res.Absence.State != api.StateSubmitted {
		t.Fatalf("result = %+v", res)
	}
	own := into[api.PersonAbsences](t, e.call("GET", "/v1/persons/"+anna.String()+"/absences?year=2026", token("anna"), nil).expect(t, http.StatusOK))
	bank := own.Balances[0].TimeBank
	if bank.BalanceMinutes != 120 || bank.PlannedMinutes != 240 || bank.AsOf == nil || bank.AsOf.Format("2006-01-02") != "2026-06-01" {
		t.Fatalf("time bank = %+v", bank)
	}

	e.feed(store.TopicTimeBank, a, nil)

	own = into[api.PersonAbsences](t, e.call("GET", "/v1/persons/"+anna.String()+"/absences?year=2026", token("anna"), nil).expect(t, http.StatusOK))
	if bank := own.Balances[0].TimeBank; bank.BalanceMinutes != 0 || bank.AsOf != nil || bank.PlannedMinutes != 240 {
		t.Fatalf("time bank after tombstone = %+v", bank)
	}
}
