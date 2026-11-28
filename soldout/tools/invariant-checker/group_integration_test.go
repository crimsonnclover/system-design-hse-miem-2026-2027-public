package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Проверяем реальный SQL чекера на исправной группе и намеренно повреждённых данных.
func TestI7DetectsBrokenGroups(t *testing.T) {
	if testing.Short() {
		t.Skip("нужен Docker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("checker"), tcpostgres.WithUsername("test"), tcpostgres.WithPassword("test"), testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pgc.Terminate(context.Background()) })
	url, err := pgc.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	// Маленькая схема без constraints позволяет проверить именно диагностику I7.
	_, err = conn.Exec(ctx, `CREATE TEMP TABLE hold_groups(id int PRIMARY KEY,event_id int,sector_id int,user_id int,count int,row_no int,first_seat_no int,created_at int,expires_at int);
 CREATE TEMP TABLE hold_group_items(group_id int,hold_id int,seat_no int);
 CREATE TEMP TABLE holds(id int,event_id int,seat_id int,user_id int,created_at int,expires_at int);
 CREATE TEMP TABLE seats(id int,sector_id int,row_no int,seat_no int);
 CREATE TEMP TABLE sectors(id int,venue_id int);
 CREATE TEMP TABLE events(id int,venue_id int);
 INSERT INTO sectors VALUES(1,1); INSERT INTO events VALUES(1,1);
 INSERT INTO seats VALUES(1,1,1,1),(2,1,1,2);
 INSERT INTO holds VALUES(1,1,1,1,100,200),(2,1,2,1,100,200);
 INSERT INTO hold_groups VALUES(1,1,1,1,2,1,1,100,200);
 INSERT INTO hold_group_items VALUES(1,1,1),(1,2,2);`)
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, want int) {
		t.Helper()
		var n int
		if err := conn.QueryRow(ctx, invariantI7.sql).Scan(&n); err != nil || n != want {
			t.Fatalf("I7=%d, ожидалось %d: %v", n, want, err)
		}
	}
	check(t, 0)
	for _, damage := range []string{
		"DELETE FROM hold_group_items WHERE hold_id=2",
		"DELETE FROM hold_group_items",
		"UPDATE seats SET seat_no=3 WHERE id=2",
		"UPDATE seats SET row_no=2 WHERE id=2",
		"UPDATE holds SET user_id=2 WHERE id=2",
		"UPDATE holds SET expires_at=300 WHERE id=2",
		"UPDATE holds SET seat_id=1 WHERE id=2",
		"DELETE FROM seats WHERE id=2",
		"UPDATE events SET venue_id=2",
	} {
		t.Run(damage, func(t *testing.T) {
			if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
				t.Fatal(err)
			}
			defer conn.Exec(ctx, "ROLLBACK")
			if _, err := conn.Exec(ctx, damage); err != nil {
				t.Fatal(err)
			}
			check(t, 1)
		})
	}
}
