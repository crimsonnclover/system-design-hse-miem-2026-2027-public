package domain

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	catalogapi "github.com/nikolaysavelev/soldout/internal/catalog/api"
)

// Group хранит состав первоначального удержания независимо от его дальнейшей оплаты.
type Group struct {
	ID, EventID, SectorID, UserID uuid.UUID
	Count, RowNo, FirstSeatNo     int
	IdempotencyKey                string
	CreatedAt, ExpiresAt          time.Time
	Holds                         []Hold
}

// AdjacentWindows находит непрерывные окна в порядке ряд/номер без изменения входа.
func AdjacentWindows(seats []catalogapi.Seat, count int, taken map[int64]bool) ([][]catalogapi.Seat, error) {
	if count < 1 || count > api.MaxTicketsPerUser {
		return nil, fmt.Errorf("%w: count должен быть от 1 до 4", api.ErrValidation)
	}
	ordered := slices.Clone(seats)
	slices.SortFunc(ordered, func(a, b catalogapi.Seat) int {
		if n := cmp.Compare(a.RowNo, b.RowNo); n != 0 {
			return n
		}
		return cmp.Compare(a.SeatNo, b.SeatNo)
	})
	var windows [][]catalogapi.Seat
	for i := 0; i+count <= len(ordered); i++ {
		window := ordered[i : i+count]
		first := window[0]
		valid := true
		ids := make(map[int64]bool, count)
		for j, seat := range window {
			if seat.ID <= 0 || seat.RowNo <= 0 || seat.SeatNo <= 0 || taken[seat.ID] || ids[seat.ID] || seat.SectorID != first.SectorID || seat.VenueID != first.VenueID || seat.RowNo != first.RowNo || seat.SeatNo != first.SeatNo+j {
				valid = false
				break
			}
			ids[seat.ID] = true
		}
		if valid {
			windows = append(windows, window)
		}
	}
	return windows, nil
}

// NewGroup задаёт единое время для всех hold. Окно уже проверено AdjacentWindows.
func NewGroup(in api.CreateGroupHoldInput, seats []catalogapi.Seat, now time.Time, ttl time.Duration) Group {
	now = now.Truncate(time.Microsecond)
	g := Group{ID: uuid.New(), EventID: in.EventID, SectorID: in.SectorID, UserID: in.UserID, Count: len(seats), RowNo: seats[0].RowNo, FirstSeatNo: seats[0].SeatNo, IdempotencyKey: in.IdempotencyKey, CreatedAt: now, ExpiresAt: now.Add(ttl)}
	for _, seat := range seats {
		g.Holds = append(g.Holds, NewHold(in.EventID, seat.ID, in.UserID, now, ttl))
	}
	return g
}

// Matches проверяет параметры повторного запроса без сравнения admission-токена.
func (g Group) Matches(in api.CreateGroupHoldInput) bool {
	return g.EventID == in.EventID && g.SectorID == in.SectorID && g.UserID == in.UserID && g.Count == in.Count
}

// ToAPI возвращает hold в порядке номеров мест.
func (g Group) ToAPI() api.GroupHold {
	out := api.GroupHold{ID: g.ID, EventID: g.EventID, SectorID: g.SectorID, UserID: g.UserID, Count: g.Count, RowNo: g.RowNo, FirstSeatNo: g.FirstSeatNo, CreatedAt: g.CreatedAt, ExpiresAt: g.ExpiresAt, Holds: make([]api.Hold, 0, len(g.Holds))}
	for _, h := range g.Holds {
		out.Holds = append(out.Holds, h.ToAPI())
	}
	return out
}
