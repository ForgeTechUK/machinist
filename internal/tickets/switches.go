package tickets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Switch is one of the fleet's switches: whether it is on, who last switched
// it, and when. It is kept in the database, so a restart leaves it as it was.
type Switch struct {
	On bool       `json:"on"`
	By string     `json:"by,omitempty"`
	At *time.Time `json:"at,omitempty"`
}

// FleetSwitch names a switch by the table that keeps it.
type FleetSwitch string

const (
	// SwitchTurbo is turbo mode: steps run on Sonnet in the place of pi.
	SwitchTurbo FleetSwitch = "fleet_turbo"
	// SwitchDrain is drain PR queue mode: a pipeline that hands out new work
	// hands out none, so the pull requests already open can merge.
	SwitchDrain FleetSwitch = "fleet_drain"
	// SwitchSkipAgy switches Antigravity off: agents treat it as out of credit
	// and run on their next choice.
	SwitchSkipAgy FleetSwitch = "fleet_skip_agy"
)

// Switch reads a switch. One nobody has touched is off.
func (s *Store) Switch(ctx context.Context, name FleetSwitch) (Switch, error) {
	var got Switch
	var on int
	var at sql.NullString
	err := s.q().QueryRowContext(ctx, fmt.Sprintf(`SELECT switched_on,switched_by,switched_at FROM %s WHERE name='fleet'`, name)).Scan(&on, &got.By, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Switch{}, nil
	}
	if err != nil {
		return Switch{}, err
	}
	got.On, got.At = on == 1, parseTime(at)
	return got, nil
}

// SetSwitch switches name on or off, as by.
func (s *Store) SetSwitch(ctx context.Context, name FleetSwitch, on bool, by string) (Switch, error) {
	value := 0
	if on {
		value = 1
	}
	if _, err := s.q().ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s(name,switched_on,switched_by,switched_at) VALUES('fleet',?,?,?)
		ON CONFLICT(name) DO UPDATE SET switched_on=excluded.switched_on,switched_by=excluded.switched_by,switched_at=excluded.switched_at`, name), value, by, stamp(s.now())); err != nil {
		return Switch{}, err
	}
	return s.Switch(ctx, name)
}
