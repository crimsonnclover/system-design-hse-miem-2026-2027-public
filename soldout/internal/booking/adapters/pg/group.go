package pg

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/domain"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
)

// LockUser использует bigint-пространство advisory-lock, отдельное от пары int у мест.
func (q *queries) LockUser(ctx context.Context, eventID, userID uuid.UUID) error {
	_, err := q.db.Exec(ctx, `/* booking.lock_user */ SELECT pg_advisory_xact_lock(hashtextextended('booking.user:' || $1::text || ':' || $2::text, 0))`, eventID, userID)
	if err != nil {
		return fmt.Errorf("booking/pg: блокировка пользователя: %w", err)
	}
	return nil
}

// TakenSeats читает первичные данные booking, включая active с истёкшим TTL до expirer.
func (q *queries) TakenSeats(ctx context.Context, eventID uuid.UUID, ids []int64) (map[int64]bool, error) {
	rows, err := q.db.Query(ctx, `/* booking.group_taken */ SELECT seat_id FROM holds WHERE event_id=$1 AND seat_id=ANY($2) AND status IN ('active','confirmed')`, eventID, ids)
	if err != nil {
		return nil, fmt.Errorf("booking/pg: занятость группы: %w", err)
	}
	defer rows.Close()
	out := make(map[int64]bool)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("booking/pg: чтение занятого места: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// FindGroup одним снимком читает группу и текущие состояния её hold.
func (q *queries) FindGroup(ctx context.Context, userID uuid.UUID, key string) (domain.Group, error) {
	rows, err := q.db.Query(ctx, `/* booking.find_group */
 SELECT g.id,g.event_id,g.sector_id,g.user_id,g.count,g.row_no,g.first_seat_no,g.idempotency_key,g.created_at,g.expires_at,
 h.id,h.event_id,h.seat_id,h.user_id,h.status,h.expires_at,h.created_at
 FROM hold_groups g JOIN hold_group_items i ON i.group_id=g.id JOIN holds h ON h.id=i.hold_id
 WHERE g.user_id=$1 AND g.idempotency_key=$2 ORDER BY i.seat_no`, userID, key)
	if err != nil {
		return domain.Group{}, fmt.Errorf("booking/pg: поиск группы: %w", err)
	}
	defer rows.Close()
	var g domain.Group
	for rows.Next() {
		var h domain.Hold
		if err := rows.Scan(&g.ID, &g.EventID, &g.SectorID, &g.UserID, &g.Count, &g.RowNo, &g.FirstSeatNo, &g.IdempotencyKey, &g.CreatedAt, &g.ExpiresAt, &h.ID, &h.EventID, &h.SeatID, &h.UserID, &h.Status, &h.ExpiresAt, &h.CreatedAt); err != nil {
			return g, fmt.Errorf("booking/pg: чтение группы: %w", err)
		}
		g.Holds = append(g.Holds, h)
	}
	if err := rows.Err(); err != nil {
		return g, err
	}
	if g.ID == uuid.Nil {
		return g, api.ErrGroupNotFound
	}
	if len(g.Holds) != g.Count {
		return g, fmt.Errorf("booking/pg: нарушен состав группы %s", g.ID)
	}
	return g, nil
}

// InsertGroup вызывается только в транзакции, включая все её hold и связи.
func (q *queries) InsertGroup(ctx context.Context, g domain.Group) error {
	_, err := q.db.Exec(ctx, `/* booking.insert_group */ INSERT INTO hold_groups(id,event_id,sector_id,user_id,count,row_no,first_seat_no,idempotency_key,created_at,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, g.ID, g.EventID, g.SectorID, g.UserID, g.Count, g.RowNo, g.FirstSeatNo, g.IdempotencyKey, g.CreatedAt, g.ExpiresAt)
	if db.IsUniqueViolation(err, "hold_groups_user_key") {
		return api.ErrIdempotencyConflict
	}
	if err != nil {
		return fmt.Errorf("booking/pg: создание группы: %w", err)
	}
	// Сохраняем все поля hold, но отправляем одну команду вместо N round trips.
	ids := make([]uuid.UUID, 0, len(g.Holds))
	events := make([]uuid.UUID, 0, len(g.Holds))
	seats := make([]int64, 0, len(g.Holds))
	users := make([]uuid.UUID, 0, len(g.Holds))
	statuses := make([]string, 0, len(g.Holds))
	expires := make([]time.Time, 0, len(g.Holds))
	created := make([]time.Time, 0, len(g.Holds))
	numbers := make([]int, 0, len(g.Holds))
	for i, h := range g.Holds {
		ids = append(ids, h.ID)
		events = append(events, h.EventID)
		seats = append(seats, h.SeatID)
		users = append(users, h.UserID)
		statuses = append(statuses, string(h.Status))
		expires = append(expires, h.ExpiresAt)
		created = append(created, h.CreatedAt)
		numbers = append(numbers, g.FirstSeatNo+i)
	}
	_, err = q.db.Exec(ctx, `/* booking.insert_group_holds */
 INSERT INTO holds(id,event_id,seat_id,user_id,status,expires_at,created_at)
 SELECT id,event_id,seat_id,user_id,status,expires_at,created_at
 FROM unnest($1::uuid[],$2::uuid[],$3::bigint[],$4::uuid[],$5::text[],$6::timestamptz[],$7::timestamptz[])
 AS h(id,event_id,seat_id,user_id,status,expires_at,created_at)`, ids, events, seats, users, statuses, expires, created)
	if db.IsUniqueViolation(err, "") {
		return api.ErrSeatHeld
	}
	if err != nil {
		return fmt.Errorf("booking/pg: пакетная запись hold: %w", err)
	}
	_, err = q.db.Exec(ctx, `/* booking.insert_group_items */
 INSERT INTO hold_group_items(group_id,hold_id,seat_no)
 SELECT $1,id,seat_no FROM unnest($2::uuid[],$3::int[]) AS i(id,seat_no)`, g.ID, ids, numbers)
	if err != nil {
		return fmt.Errorf("booking/pg: пакетная запись состава: %w", err)
	}
	return nil
}
