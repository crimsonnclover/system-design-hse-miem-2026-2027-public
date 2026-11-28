package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	catalogapi "github.com/nikolaysavelev/soldout/internal/catalog/api"
)

func TestAdjacentWindows(t *testing.T) {
	seats := []catalogapi.Seat{{ID: 4, RowNo: 2, SeatNo: 1}, {ID: 3, RowNo: 1, SeatNo: 4}, {ID: 2, RowNo: 1, SeatNo: 2}, {ID: 1, RowNo: 1, SeatNo: 1}}
	for _, n := range []int{0, 5} {
		if _, err := AdjacentWindows(seats, n, nil); !errors.Is(err, api.ErrValidation) {
			t.Fatalf("count=%d: %v", n, err)
		}
	}
	windows, err := AdjacentWindows(seats, 2, nil)
	if err != nil || len(windows) != 1 || windows[0][0].ID != 1 || windows[0][1].ID != 2 {
		t.Fatalf("неверные окна: %v %v", windows, err)
	}
	if seats[0].ID != 4 {
		t.Fatal("изменён входной массив")
	}
	windows, _ = AdjacentWindows(seats, 2, map[int64]bool{2: true})
	if len(windows) != 0 {
		t.Fatal("окно пересекает занятое место")
	}
	windows, _ = AdjacentWindows(seats, 1, nil)
	if len(windows) != 4 {
		t.Fatal("одиночные места тоже допустимы")
	}
	seats[3].SectorID = uuid.New()
	windows, _ = AdjacentWindows(seats, 2, nil)
	if len(windows) != 0 {
		t.Fatal("окно пересекает секторы")
	}
}

func TestNewGroupSharedTimesAndIdentity(t *testing.T) {
	seats := []catalogapi.Seat{{ID: 1, RowNo: 1, SeatNo: 1}, {ID: 2, RowNo: 1, SeatNo: 2}, {ID: 3, RowNo: 1, SeatNo: 3}, {ID: 4, RowNo: 1, SeatNo: 4}}
	windows, err := AdjacentWindows(seats, 4, nil)
	if err != nil || len(windows) != 1 {
		t.Fatal(windows, err)
	}
	in := api.CreateGroupHoldInput{EventID: uuid.New(), SectorID: uuid.New(), UserID: uuid.New(), Count: 4, IdempotencyKey: "key"}
	g := NewGroup(in, windows[0], time.Now(), 10*time.Minute)
	if len(g.Holds) != 4 || !g.Matches(in) {
		t.Fatal("неверная группа")
	}
	seen := map[uuid.UUID]bool{}
	for _, h := range g.Holds {
		if seen[h.ID] || !h.CreatedAt.Equal(g.CreatedAt) || !h.ExpiresAt.Equal(g.ExpiresAt) || h.EventID != in.EventID || h.UserID != in.UserID {
			t.Fatal("нарушены свойства hold")
		}
		seen[h.ID] = true
	}
	in.Count = 3
	if g.Matches(in) {
		t.Fatal("другой размер принят за повтор")
	}
}
