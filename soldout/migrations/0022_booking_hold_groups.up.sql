CREATE TABLE hold_groups (
    id uuid PRIMARY KEY,
    event_id uuid NOT NULL,
    sector_id uuid NOT NULL,
    user_id uuid NOT NULL,
    count integer NOT NULL CHECK (count BETWEEN 1 AND 4),
    row_no integer NOT NULL CHECK (row_no > 0),
    first_seat_no integer NOT NULL CHECK (first_seat_no > 0),
    idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at),
    CONSTRAINT hold_groups_user_key UNIQUE (user_id, idempotency_key)
);
COMMENT ON TABLE hold_groups IS 'booking: атомарно созданные группы смежных мест, ожидаемый размер и ключ повтора';

CREATE TABLE hold_group_items (
    group_id uuid NOT NULL REFERENCES hold_groups(id),
    hold_id uuid NOT NULL UNIQUE REFERENCES holds(id),
    seat_no integer NOT NULL CHECK (seat_no > 0),
    PRIMARY KEY (group_id, hold_id),
    UNIQUE (group_id, seat_no)
);
COMMENT ON TABLE hold_group_items IS 'booking: неизменяемый исторический состав группы удержаний';
