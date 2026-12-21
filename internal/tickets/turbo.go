package tickets

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Turbo is turbo mode's switch: whether it is on, who last switched it, and
// when. It is kept in the database, so a restart leaves it as it was.
type Turbo struct {
	On bool       `json:"on"`
	By string     `json:"by,omitempty"`
	At *time.Time `json:"at,omitempty"`
}

// Turbo reads the switch. One nobody has touched is off.
func (s *Store) Turbo(ctx context.Context) (Turbo, error) {
	var turbo Turbo
	var on int
	var at sql.NullString
	err := s.q().QueryRowContext(ctx, `SELECT switched_on,switched_by,switched_at FROM fleet_turbo WHERE name='fleet'`).Scan(&on, &turbo.By, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Turbo{}, nil
	}
	if err != nil {
		return Turbo{}, err
	}
	turbo.On, turbo.At = on == 1, parseTime(at)
	return turbo, nil
}

// SetTurbo switches turbo mode on or off, as by.
func (s *Store) SetTurbo(ctx context.Context, on bool, by string) (Turbo, error) {
	value := 0
	if on {
		value = 1
	}
	if _, err := s.q().ExecContext(ctx, `INSERT INTO fleet_turbo(name,switched_on,switched_by,switched_at) VALUES('fleet',?,?,?)
		ON CONFLICT(name) DO UPDATE SET switched_on=excluded.switched_on,switched_by=excluded.switched_by,switched_at=excluded.switched_at`, value, by, stamp(s.now())); err != nil {
		return Turbo{}, err
	}
	return s.Turbo(ctx)
}
