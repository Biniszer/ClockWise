package http

import (
	"fmt"
	"net/http"

	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/schedules/gen/api"
)

func (a API) PersonChanges(w http.ResponseWriter, r *http.Request, params api.PersonChangesParams) {
	if n := len(params.Person); n == 0 || n > push.MaxPersons {
		problem(w, r, http.StatusBadRequest, "validation", fmt.Sprintf("person: 1..%d ids", push.MaxPersons))
		return
	}
	if err := a.store.Watch(r.Context(), actor(r), params.Person); err != nil {
		fail(w, r, err)
		return
	}
	a.hub.Serve(w, r, params.Person)
}
