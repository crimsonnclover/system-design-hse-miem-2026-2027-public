package pg_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	bookingpg "github.com/nikolaysavelev/soldout/internal/booking/adapters/pg"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/app"
	"github.com/nikolaysavelev/soldout/internal/booking/domain"
	catalogpg "github.com/nikolaysavelev/soldout/internal/catalog/adapters/pg"
	catalogapi "github.com/nikolaysavelev/soldout/internal/catalog/api"
	catalogapp "github.com/nikolaysavelev/soldout/internal/catalog/app"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
	ticketpg "github.com/nikolaysavelev/soldout/internal/ticketing/adapters/pg"
	ticketapp "github.com/nikolaysavelev/soldout/internal/ticketing/app"
	"github.com/nikolaysavelev/soldout/migrations"
)

// limitedCatalog ограничивает размер тестового зала, сохраняя реальный API каталога.
type limitedCatalog struct {
	catalogapi.Service
	limit int
}

func (c limitedCatalog) SectorGeometry(ctx context.Context, id uuid.UUID) (catalogapi.SectorGeometry, error) {
	g, err := c.Service.SectorGeometry(ctx, id)
	if len(g.Seats) > c.limit {
		g.Seats = g.Seats[:c.limit]
	}
	return g, err
}

type rejectedPayment struct{}

func (rejectedPayment) Charge(context.Context, api.ChargeRequest) (api.ChargeResult, error) {
	return api.ChargeResult{Succeeded: false, Reason: "тестовый отказ"}, nil
}

// unlockedStore воспроизводит исходный протокол lesson-5: лимит читается без lock пользователя.
// Барьер заставляет два запроса увидеть одно и то же число hold до вставки.
type unlockedStore struct {
	app.Store
	readers atomic.Int32
	release chan struct{}
}
type unlockedTx struct {
	app.Tx
	owner *unlockedStore
}

func (s *unlockedStore) InTx(ctx context.Context, fn func(app.Tx) error) error {
	return s.Store.InTx(ctx, func(tx app.Tx) error { return fn(unlockedTx{Tx: tx, owner: s}) })
}
func (t unlockedTx) LockUser(context.Context, uuid.UUID, uuid.UUID) error { return nil }
func (t unlockedTx) CountUserHolds(ctx context.Context, event, user uuid.UUID) (int, error) {
	n, err := t.Tx.CountUserHolds(ctx, event, user)
	if err != nil {
		return n, err
	}
	if t.owner.readers.Add(1) == 2 {
		close(t.owner.release)
	}
	select {
	case <-t.owner.release:
		return n, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestGroupHoldPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("нужен Docker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("soldout"), tcpostgres.WithUsername("soldout"), tcpostgres.WithPassword("soldout"), testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pgc.Terminate(context.Background()) })
	url, err := pgc.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, url, slog.Default()); err != nil {
		t.Fatal(err)
	}
	pool, err := db.NewPool(ctx, url, db.PoolOptions{MaxConns: 40}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Seed(ctx, pool, 3000, nil); err != nil {
		t.Fatal(err)
	}
	catalog := catalogapp.New(catalogpg.New(pool), nil, catalogapp.Options{}, nil, slog.Default())
	store := bookingpg.New(pool)
	tickets := ticketapp.New(ticketpg.New(pool), slog.Default())
	service := func(limit int, pay api.PaymentGateway) *app.Service {
		return app.New(store, limitedCatalog{Service: catalog, limit: limit}, fakeQueue{}, pay, tickets, app.Options{HoldTTL: time.Minute, TicketPriceMinor: 100}, slog.Default())
	}
	event := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	sector := uuid.MustParse("30000000-0000-4000-8000-0000000003e9")
	input := func(n int) api.CreateGroupHoldInput {
		return api.CreateGroupHoldInput{EventID: event, SectorID: sector, UserID: uuid.New(), Count: n, IdempotencyKey: uuid.NewString(), AdmissionToken: "ok"}
	}
	reset := func(t *testing.T) {
		t.Helper()
		if _, err := pool.Exec(ctx, "/* test.reset */ TRUNCATE hold_group_items,hold_groups,order_items,orders,holds,tickets,payments,outbox CASCADE"); err != nil {
			t.Fatal(err)
		}
	}
	count := func(t *testing.T, sql string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, "/* test.count */ "+sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("migration_down_up", func(t *testing.T) {
		for _, name := range []string{"0022_booking_hold_groups.down.sql", "0022_booking_hold_groups.up.sql"} {
			sql, err := migrations.FS.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, string(sql)); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("checkout_replay_release", func(t *testing.T) {
		reset(t)
		svc := service(50, fakePayment{})
		in := input(4)
		g, created, err := svc.CreateGroupHold(ctx, in)
		if err != nil || !created || len(g.Holds) != 4 {
			t.Fatalf("%+v %v %v", g, created, err)
		}
		data, _ := json.Marshal(g)
		if len(data) > 2048 {
			t.Fatalf("ответ %d байт", len(data))
		}
		if count(t, "SELECT count(*) FROM hold_groups") != 1 || count(t, "SELECT count(*) FROM holds") != 4 {
			t.Fatal("неверное число записей")
		}
		// Представляем, что первый ответ клиент не получил: повтор восстанавливает те же ID.
		again, created, err := svc.CreateGroupHold(ctx, in)
		if err != nil || created || again.ID != g.ID || again.Holds[0].ID != g.Holds[0].ID || !again.ExpiresAt.Equal(g.ExpiresAt) {
			t.Fatalf("повтор: %+v %v", again, err)
		}
		var ids []uuid.UUID
		for _, h := range g.Holds {
			ids = append(ids, h.ID)
		}
		order, _, err := svc.CreateOrder(ctx, api.CreateOrderInput{UserID: in.UserID, HoldIDs: ids, IdempotencyKey: "group-order"})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if _, err := svc.PayOrder(ctx, api.PayOrderInput{OrderID: order.ID}); err != nil {
				t.Fatal(err)
			}
		}
		if count(t, "SELECT count(*) FROM tickets") != 4 {
			t.Fatal("билеты отсутствуют или продублированы")
		}
		again, _, err = svc.CreateGroupHold(ctx, in)
		if err != nil || again.Holds[0].Status != api.HoldConfirmed {
			t.Fatalf("повтор после pay: %+v %v", again, err)
		}
		in2 := input(2)
		g2, _, err := svc.CreateGroupHold(ctx, in2)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.ReleaseHold(ctx, g2.Holds[0].ID); err != nil {
			t.Fatal(err)
		}
		replay, _, err := svc.CreateGroupHold(ctx, in2)
		if err != nil || replay.Holds[0].Status != api.HoldReleased || replay.Holds[1].Status != api.HoldActive {
			t.Fatalf("частичное освобождение: %+v %v", replay, err)
		}
	})
	t.Run("concurrent_groups_and_single", func(t *testing.T) {
		reset(t)
		svc := service(4, fakePayment{})
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make(chan error, 20)
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				if i%2 == 0 {
					_, _, err := svc.CreateGroupHold(ctx, input(4))
					results <- err
				} else {
					_, err := svc.CreateHold(ctx, api.CreateHoldInput{EventID: event, SeatID: 1, UserID: uuid.New(), AdmissionToken: "ok"})
					results <- err
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(results)
		wins := 0
		for err := range results {
			if err == nil {
				wins++
			} else if !errors.Is(err, api.ErrSeatHeld) && !errors.Is(err, api.ErrGroupUnavailable) && !errors.Is(err, api.ErrGroupContention) {
				t.Fatal(err)
			}
		}
		if wins != 1 {
			t.Fatalf("победителей %d", wins)
		}
		if count(t, "SELECT count(*) FROM (SELECT seat_id FROM holds WHERE status='active' GROUP BY seat_id HAVING count(*)>1) x") != 0 {
			t.Fatal("пересечение мест")
		}
	})
	t.Run("parallel_replays", func(t *testing.T) {
		reset(t)
		svc := service(50, fakePayment{})
		in := input(4)
		start := make(chan struct{})
		var wg sync.WaitGroup
		groups := make(chan api.GroupHold, 20)
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				g, _, err := svc.CreateGroupHold(ctx, in)
				if err != nil {
					t.Error(err)
					return
				}
				groups <- g
			}()
		}
		close(start)
		wg.Wait()
		close(groups)
		var id uuid.UUID
		for g := range groups {
			if id != uuid.Nil && g.ID != id {
				t.Error("разные группы для одного ключа")
			}
			id = g.ID
		}
		if count(t, "SELECT count(*) FROM hold_groups") != 1 || count(t, "SELECT count(*) FROM holds") != 4 {
			t.Fatal("повтор создал новый эффект")
		}
		for _, mutate := range []func(*api.CreateGroupHoldInput){func(i *api.CreateGroupHoldInput) { i.Count = 3 }, func(i *api.CreateGroupHoldInput) { i.EventID = uuid.New() }, func(i *api.CreateGroupHoldInput) { i.SectorID = uuid.New() }} {
			changed := in
			mutate(&changed)
			if _, _, err := svc.CreateGroupHold(ctx, changed); !errors.Is(err, api.ErrIdempotencyConflict) {
				t.Fatal(err)
			}
		}
	})
	t.Run("user_limit_mixed", func(t *testing.T) {
		for iteration := 0; iteration < 5; iteration++ {
			reset(t)
			svc := service(50, fakePayment{})
			in := input(3)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					var err error
					if i%2 == 0 {
						other := in
						other.IdempotencyKey = uuid.NewString()
						_, _, err = svc.CreateGroupHold(ctx, other)
					} else {
						_, err = svc.CreateHold(ctx, api.CreateHoldInput{EventID: event, SeatID: int64(100 + i), UserID: in.UserID, AdmissionToken: "ok"})
					}
					if err != nil && !errors.Is(err, api.ErrHoldLimit) {
						t.Error(err)
					}
				}(i)
			}
			close(start)
			wg.Wait()
			if n := count(t, "SELECT count(*) FROM holds WHERE status IN ('active','confirmed')"); n > 4 || n < 3 {
				t.Fatalf("лимит: %d", n)
			}
		}
	})
	t.Run("lesson5_limit_regression", func(t *testing.T) {
		for _, legacy := range []bool{true, false} {
			reset(t)
			user := uuid.New()
			fixed := service(50, fakePayment{})
			for seat := int64(20); seat < 23; seat++ {
				if _, err := fixed.CreateHold(ctx, api.CreateHoldInput{EventID: event, SeatID: seat, UserID: user, AdmissionToken: "ok"}); err != nil {
					t.Fatal(err)
				}
			}
			svc := fixed
			if legacy {
				svc = app.New(&unlockedStore{Store: store, release: make(chan struct{})}, catalog, fakeQueue{}, fakePayment{}, tickets, app.Options{HoldTTL: time.Minute}, slog.Default())
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			for seat := int64(23); seat < 25; seat++ {
				wg.Add(1)
				go func(seat int64) {
					defer wg.Done()
					<-start
					_, err := svc.CreateHold(ctx, api.CreateHoldInput{EventID: event, SeatID: seat, UserID: user, AdmissionToken: "ok"})
					if err != nil && (legacy || !errors.Is(err, api.ErrHoldLimit)) {
						t.Error(err)
					}
				}(seat)
			}
			close(start)
			wg.Wait()
			want := 4
			if legacy {
				want = 5
			}
			n := count(t, "SELECT count(*) FROM holds WHERE status='active'")
			if n != want {
				t.Fatalf("legacy=%v: получено %d, ожидалось %d", legacy, n, want)
			}
			t.Logf("legacy=%v: active holds=%d", legacy, n)
		}
	})

	t.Run("rollback_partial_insert_and_cancel", func(t *testing.T) {
		reset(t)
		svc := service(50, fakePayment{})
		if _, err := svc.CreateHold(ctx, api.CreateHoldInput{EventID: event, SeatID: 2, UserID: uuid.New(), AdmissionToken: "ok"}); err != nil {
			t.Fatal(err)
		}
		geometry, err := catalog.SectorGeometry(ctx, sector)
		if err != nil {
			t.Fatal(err)
		}
		g := domain.NewGroup(input(3), geometry.Seats[:3], time.Now(), time.Minute)
		err = store.InTx(ctx, func(tx app.Tx) error { return tx.InsertGroup(ctx, g) })
		if !errors.Is(err, api.ErrSeatHeld) {
			t.Fatal(err)
		}
		if count(t, "SELECT count(*) FROM holds") != 1 || count(t, "SELECT count(*) FROM hold_groups") != 0 || count(t, "SELECT count(*) FROM hold_group_items") != 0 {
			t.Fatal("частичный commit")
		}
		reset(t)
		cancelCtx, stop := context.WithCancel(ctx)
		err = store.InTx(cancelCtx, func(tx app.Tx) error {
			if err := tx.InsertGroup(cancelCtx, g); err != nil {
				return err
			}
			stop()
			return cancelCtx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if count(t, "SELECT count(*) FROM holds") != 0 || count(t, "SELECT count(*) FROM hold_groups") != 0 {
			t.Fatal("отмена оставила записи")
		}
	})
	t.Run("rejected_payment_and_expired_replay", func(t *testing.T) {
		reset(t)
		svc := service(50, rejectedPayment{})
		in := input(2)
		g, _, err := svc.CreateGroupHold(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		order, _, err := svc.CreateOrder(ctx, api.CreateOrderInput{UserID: in.UserID, HoldIDs: []uuid.UUID{g.Holds[0].ID, g.Holds[1].ID}, IdempotencyKey: "declined"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PayOrder(ctx, api.PayOrderInput{OrderID: order.ID}); !errors.Is(err, api.ErrPaymentFailed) {
			t.Fatal(err)
		}
		if count(t, "SELECT count(*) FROM holds WHERE status='active'") != 0 {
			t.Fatal("отклонённая оплата не освободила группу")
		}
		in = input(2)
		geometry, _ := catalog.SectorGeometry(ctx, sector)
		expired := domain.NewGroup(in, geometry.Seats[:2], time.Now().Add(-time.Hour), time.Minute)
		if err := store.InTx(ctx, func(tx app.Tx) error { return tx.InsertGroup(ctx, expired) }); err != nil {
			t.Fatal(err)
		}
		if _, err := store.ExpireHoldsBatch(ctx, time.Now(), 100); err != nil {
			t.Fatal(err)
		}
		replay, created, err := svc.CreateGroupHold(ctx, in)
		if err != nil || created || replay.ID != expired.ID || replay.Holds[0].Status != api.HoldReleased || !replay.ExpiresAt.Equal(expired.ExpiresAt) {
			t.Fatalf("истёкшая группа: %+v %v", replay, err)
		}
	})
	t.Run("validation_and_geometry", func(t *testing.T) {
		reset(t)
		svc := service(50, fakePayment{})
		for _, tt := range []struct {
			sector string
			want   error
		}{
			{"30000000-0000-4000-8000-0000000003ea", api.ErrValidation},
			{"30000000-0000-4000-8000-0000000007d1", api.ErrSeatNotInEvent},
			{"30000000-0000-4000-8000-000000000000", catalogapi.ErrSectorNotFound},
		} {
			in := input(2)
			in.SectorID = uuid.MustParse(tt.sector)
			if _, _, err := svc.CreateGroupHold(ctx, in); !errors.Is(err, tt.want) {
				t.Fatalf("%s: %v", tt.sector, err)
			}
		}
		in := input(2)
		in.EventID = uuid.MustParse("10000000-0000-4000-8000-000000000003")
		if _, _, err := svc.CreateGroupHold(ctx, in); !errors.Is(err, api.ErrSalesClosed) {
			t.Fatal(err)
		}
		geometry, err := catalog.SectorGeometry(ctx, sector)
		if err != nil || len(geometry.Seats) != 1000 || geometry.Seats[50].RowNo != 2 {
			t.Fatalf("геометрия: %+v %v", geometry, err)
		}
		if count(t, "SELECT count(*) FROM holds") != 0 {
			t.Fatal("валидация создала hold")
		}
	})
}
