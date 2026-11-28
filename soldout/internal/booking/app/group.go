package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/domain"
	catalogapi "github.com/nikolaysavelev/soldout/internal/catalog/api"
	"github.com/nikolaysavelev/soldout/internal/platform/otel"
	queueapi "github.com/nikolaysavelev/soldout/internal/queue/api"
)

// GroupReader — запросы, выполняемые как вне транзакции, так и внутри неё.
type GroupReader interface {
	FindGroup(ctx context.Context, userID uuid.UUID, key string) (domain.Group, error)
	TakenSeats(ctx context.Context, eventID uuid.UUID, ids []int64) (map[int64]bool, error)
}

const maxGroupAttempts = 32

// CreateGroupHold удерживает один отрезок. Повтор никогда не продлевает его TTL.
func (s *Service) CreateGroupHold(ctx context.Context, in api.CreateGroupHoldInput) (_ api.GroupHold, created bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ctx, span := otel.Start(ctx, "booking.CreateGroupHold", otel.Int("group.count", in.Count))
	defer otel.End(span, &err)
	if in.EventID == uuid.Nil || in.SectorID == uuid.Nil || in.UserID == uuid.Nil || in.Count < 1 || in.Count > api.MaxTicketsPerUser || strings.TrimSpace(in.IdempotencyKey) == "" || len(in.IdempotencyKey) > 128 {
		return api.GroupHold{}, false, fmt.Errorf("%w: нужны event_id, sector_id, user_id, count 1–4 и ключ длиной 1–128 байт", api.ErrValidation)
	}
	if err := s.queue.Validate(ctx, in.AdmissionToken, in.EventID, in.UserID); err != nil {
		if errors.Is(err, queueapi.ErrAdmissionInvalid) {
			return api.GroupHold{}, false, api.ErrAdmissionRequired
		}
		return api.GroupHold{}, false, err
	}
	if g, err := s.store.FindGroup(ctx, in.UserID, in.IdempotencyKey); err == nil {
		return groupReplay(g, in)
	} else if !errors.Is(err, api.ErrGroupNotFound) {
		return api.GroupHold{}, false, err
	}
	event, err := s.catalog.GetEvent(ctx, in.EventID)
	if err != nil {
		return api.GroupHold{}, false, err
	}
	if event.SalesState != catalogapi.SalesOpen {
		return api.GroupHold{}, false, api.ErrSalesClosed
	}
	geometry, err := s.catalog.SectorGeometry(ctx, in.SectorID)
	if err != nil {
		return api.GroupHold{}, false, err
	}
	if geometry.VenueID != event.VenueID {
		return api.GroupHold{}, false, api.ErrSeatNotInEvent
	}
	if geometry.Kind != catalogapi.SectorSeated {
		return api.GroupHold{}, false, fmt.Errorf("%w: групповой hold доступен только для нумерованных мест", api.ErrValidation)
	}
	ids := make([]int64, 0, len(geometry.Seats))
	for _, seat := range geometry.Seats {
		ids = append(ids, seat.ID)
	}
	taken, err := s.store.TakenSeats(ctx, in.EventID, ids)
	if err != nil {
		return api.GroupHold{}, false, err
	}
	windows, err := domain.AdjacentWindows(geometry.Seats, in.Count, taken)
	if err != nil {
		return api.GroupHold{}, false, err
	}
	for attempt, seats := range windows {
		if attempt >= maxGroupAttempts {
			return api.GroupHold{}, false, api.ErrGroupContention
		}
		otel.SetAttributes(ctx, otel.Int("group.attempts", attempt+1))
		var g domain.Group
		created = false
		err = s.store.InTx(ctx, func(tx Tx) error {
			if err := tx.LockUser(ctx, in.EventID, in.UserID); err != nil {
				return err
			}
			existing, err := tx.FindGroup(ctx, in.UserID, in.IdempotencyKey)
			if err == nil {
				if !existing.Matches(in) {
					return api.ErrIdempotencyConflict
				}
				g = existing
				return nil
			}
			if !errors.Is(err, api.ErrGroupNotFound) {
				return err
			}
			n, err := tx.CountUserHolds(ctx, in.EventID, in.UserID)
			if err != nil {
				return err
			}
			if n+in.Count > api.MaxTicketsPerUser {
				return api.ErrHoldLimit
			}
			seatIDs := make([]int64, 0, len(seats))
			for _, seat := range seats {
				seatIDs = append(seatIDs, seat.ID)
			}
			slices.Sort(seatIDs)
			for _, id := range seatIDs {
				if err := tx.LockSeat(ctx, in.EventID, id); err != nil {
					return err
				}
			}
			occupied, err := tx.TakenSeats(ctx, in.EventID, seatIDs)
			if err != nil {
				return err
			}
			if len(occupied) > 0 {
				return api.ErrSeatHeld
			}
			g = domain.NewGroup(in, seats, s.now(), s.opts.HoldTTL)
			if err := tx.InsertGroup(ctx, g); err != nil {
				return err
			}
			created = true
			return nil
		})
		if errors.Is(err, api.ErrSeatHeld) {
			continue
		}
		if errors.Is(err, api.ErrIdempotencyConflict) {
			// Один ключ пользователя может одновременно прийти для разных мероприятий.
			if existing, readErr := s.store.FindGroup(ctx, in.UserID, in.IdempotencyKey); readErr == nil {
				return groupReplay(existing, in)
			}
		}
		if err != nil {
			return api.GroupHold{}, false, err
		}
		if created {
			for _, h := range g.Holds {
				s.publishSeat(ctx, h.EventID, h.SeatID, api.SeatStateHeld, h.ID)
			}
		}
		return g.ToAPI(), created, nil
	}
	// Конкурентный повтор мог завершиться между первым чтением ключа и снимком занятости.
	if g, err := s.store.FindGroup(ctx, in.UserID, in.IdempotencyKey); err == nil {
		return groupReplay(g, in)
	} else if !errors.Is(err, api.ErrGroupNotFound) {
		return api.GroupHold{}, false, err
	}
	if len(windows) > 0 {
		return api.GroupHold{}, false, api.ErrGroupContention
	}
	return api.GroupHold{}, false, api.ErrGroupUnavailable
}

func groupReplay(g domain.Group, in api.CreateGroupHoldInput) (api.GroupHold, bool, error) {
	if !g.Matches(in) {
		return api.GroupHold{}, false, api.ErrIdempotencyConflict
	}
	return g.ToAPI(), false, nil
}
