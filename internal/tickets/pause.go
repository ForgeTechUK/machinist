package tickets

import (
	"context"
	"database/sql"
	"errors"
)

// Pause is a person's pause of the fleet. It is kept in the database, so a
// deploy that restarts the control plane doesn't lift the pause it set.
type Pause struct {
	Reason string `json:"reason"`
	Mode   string `json:"mode"`
}

// FleetPause is the pause in force, or nil when the fleet isn't paused.
func (s *Store) FleetPause(ctx context.Context) (*Pause, error) {
	var pause Pause
	err := s.q().QueryRowContext(ctx, `SELECT reason,mode FROM fleet_pause WHERE name='fleet'`).Scan(&pause.Reason, &pause.Mode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &pause, nil
}

// PauseFleet pauses the fleet, replacing any pause in force.
func (s *Store) PauseFleet(ctx context.Context, pause Pause) error {
	_, err := s.q().ExecContext(ctx, `INSERT INTO fleet_pause(name,reason,mode) VALUES('fleet',?,?)
		ON CONFLICT(name) DO UPDATE SET reason=excluded.reason,mode=excluded.mode`, pause.Reason, pause.Mode)
	return err
}

// ResumeFleet lifts the pause, and reports whether there was one.
func (s *Store) ResumeFleet(ctx context.Context) (bool, error) {
	result, err := s.q().ExecContext(ctx, `DELETE FROM fleet_pause WHERE name='fleet'`)
	if err != nil {
		return false, err
	}
	lifted, err := result.RowsAffected()
	return lifted > 0, err
}
