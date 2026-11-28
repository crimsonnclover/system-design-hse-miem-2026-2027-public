package http

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	catalogapi "github.com/nikolaysavelev/soldout/internal/catalog/api"
)

type groupService struct {
	api.Service
	created bool
	err     error
	got     api.CreateGroupHoldInput
	calls   int
}

func (s *groupService) CreateGroupHold(_ context.Context, in api.CreateGroupHoldInput) (api.GroupHold, bool, error) {
	s.got = in
	s.calls++
	return api.GroupHold{ID: uuid.New(), Count: in.Count, Holds: make([]api.Hold, in.Count)}, s.created, s.err
}

func TestGroupRoute(t *testing.T) {
	for _, tt := range []struct {
		name    string
		err     error
		created bool
		status  int
		code    string
	}{
		{"created", nil, true, 201, ""}, {"replay", nil, false, 200, ""},
		{"busy", api.ErrGroupContention, false, 409, "group_contention"}, {"unavailable", api.ErrGroupUnavailable, false, 409, "group_unavailable"},
		{"key", api.ErrIdempotencyConflict, false, 409, "idempotency_conflict"}, {"limit", api.ErrHoldLimit, false, 422, "hold_limit"},
		{"sector", catalogapi.ErrSectorNotFound, false, 404, "not_found"}, {"admission", api.ErrAdmissionRequired, false, 401, "admission_required"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := &groupService{created: tt.created, err: tt.err}
			r := chi.NewRouter()
			New(svc).Mount(r)
			req := httptest.NewRequest("POST", "/v1/holds/group", strings.NewReader(`{"event_id":"10000000-0000-4000-8000-000000000001","sector_id":"30000000-0000-4000-8000-0000000003e9","user_id":"40000000-0000-4000-8000-000000000001","count":4}`))
			req.Header.Set("Idempotency-Key", "key")
			req.Header.Set("X-Admission-Token", "token")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tt.status || svc.got.Count != 4 || svc.got.IdempotencyKey != "key" || svc.got.AdmissionToken != "token" {
				t.Fatalf("ответ %d: %s, вход %+v", w.Code, w.Body, svc.got)
			}
			if tt.code != "" {
				var body struct{ Error struct{ Code string } }
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error.Code != tt.code {
					t.Fatal(w.Body.String(), err)
				}
			}
		})
	}
}

func TestGroupRejectsMalformedBody(t *testing.T) {
	for _, body := range []string{`{`, `{"count":1.5}`, `{"count":"3"}`, `{"event_id":"bad"}`, `{"unknown":1}`} {
		svc := &groupService{}
		r := chi.NewRouter()
		New(svc).Mount(r)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/v1/holds/group", strings.NewReader(body)))
		if w.Code != 400 || svc.calls != 0 {
			t.Fatalf("%s → %d, calls=%d", body, w.Code, svc.calls)
		}
	}
}
