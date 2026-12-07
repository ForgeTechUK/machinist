package tickets

import (
	"context"
	"errors"
	"time"
)

// PruneQuietJobs deletes the done jobs of the named automations once they
// have been done for longer than age, so a frequent automation does not fill
// the jobs board. Each automation's newest job is kept, so the Automations
// page still shows its latest run. Failed and cancelled jobs are never
// removed: they stay for a person to see. It returns how many it deleted.
func (s *Store) PruneQuietJobs(ctx context.Context, automations []string, age time.Duration) (int, error) {
	if len(automations) == 0 || age <= 0 {
		return 0, nil
	}
	cutoff := stamp(s.now().UTC().Add(-age))
	deleted := 0
	for _, name := range automations {
		source := ScheduleIntake(name)
		rows, err := s.q().QueryContext(ctx, `SELECT id FROM tickets
  WHERE source=? AND state=? AND updated_at < ?
    AND id <> (SELECT n.id FROM tickets n WHERE n.source=? ORDER BY n.created_at DESC, n.id DESC LIMIT 1)`,
			source, StateDone, cutoff, source)
		if err != nil {
			return deleted, err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				_ = rows.Close()
				return deleted, err
			}
			ids = append(ids, id)
		}
		if err = rows.Close(); err != nil {
			return deleted, err
		}
		for _, id := range ids {
			switch err := s.DeleteTicket(ctx, id); {
			case err == nil:
				deleted++
			case errors.Is(err, ErrNotFound), errors.Is(err, ErrStillWorking):
			default:
				return deleted, err
			}
		}
	}
	return deleted, nil
}

// ScheduleIntake is the intake of the jobs an automation starts.
func ScheduleIntake(automation string) string { return sourceSchedulePrefix + automation }
