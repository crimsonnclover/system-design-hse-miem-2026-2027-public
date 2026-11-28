package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/domain"
	catalogapi "github.com/nikolaysavelev/soldout/internal/catalog/api"
	queueapi "github.com/nikolaysavelev/soldout/internal/queue/api"
)

type groupQueue struct {
	queueapi.Service
	err error
}

func (q groupQueue) Validate(context.Context, string, uuid.UUID, uuid.UUID) error { return q.err }

type replayStore struct {
	Store
	g domain.Group
}

func (s replayStore) FindGroup(context.Context, uuid.UUID, string) (domain.Group, error) {
	return s.g, nil
}

func TestGroupValidationBeforeIO(t *testing.T) {
	valid := api.CreateGroupHoldInput{EventID: uuid.New(), SectorID: uuid.New(), UserID: uuid.New(), Count: 2, IdempotencyKey: "k"}
	for _, edit := range []func(*api.CreateGroupHoldInput){func(i *api.CreateGroupHoldInput) { i.Count = 0 }, func(i *api.CreateGroupHoldInput) { i.Count = 5 }, func(i *api.CreateGroupHoldInput) { i.UserID = uuid.Nil }, func(i *api.CreateGroupHoldInput) { i.EventID = uuid.Nil }, func(i *api.CreateGroupHoldInput) { i.SectorID = uuid.Nil }, func(i *api.CreateGroupHoldInput) { i.IdempotencyKey = " " }, func(i *api.CreateGroupHoldInput) { i.IdempotencyKey = strings.Repeat("x", 129) }} {
		in := valid
		edit(&in)
		s := New(nil, nil, nil, nil, nil, Options{}, slog.Default())
		if _, _, err := s.CreateGroupHold(context.Background(), in); !errors.Is(err, api.ErrValidation) {
			t.Fatal(err)
		}
	}
	s := New(nil, nil, groupQueue{err: queueapi.ErrAdmissionInvalid}, nil, nil, Options{}, slog.Default())
	if _, _, err := s.CreateGroupHold(context.Background(), valid); !errors.Is(err, api.ErrAdmissionRequired) {
		t.Fatal(err)
	}
}

func TestGroupReplaySkipsCatalogAndPreservesExpiry(t *testing.T) {
	in := api.CreateGroupHoldInput{EventID: uuid.New(), SectorID: uuid.New(), UserID: uuid.New(), Count: 1, IdempotencyKey: "k"}
	g := domain.NewGroup(in, []catalogapi.Seat{{ID: 1, RowNo: 1, SeatNo: 1}}, time.Now().Add(-time.Hour), time.Minute)
	g.Holds[0].Status = api.HoldReleased
	s := New(replayStore{g: g}, nil, groupQueue{}, nil, nil, Options{}, slog.Default())
	got, created, err := s.CreateGroupHold(context.Background(), in)
	if err != nil || created || got.ID != g.ID || !got.ExpiresAt.Equal(g.ExpiresAt) || got.Holds[0].Status != api.HoldReleased {
		t.Fatalf("%+v %v %v", got, created, err)
	}
	in.Count = 2
	if _, _, err := s.CreateGroupHold(context.Background(), in); !errors.Is(err, api.ErrIdempotencyConflict) {
		t.Fatal(err)
	}
}
