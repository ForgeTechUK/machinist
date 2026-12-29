package tickets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// Jobs that wait for the same model credit pool all come due together, and
// every one of them parks again when the credit is still out. So one, the
// pool's lead, resumes first, and the others stay parked until its agent has
// started.

// poolOfTicket is the credit pool the ticket last parked to wait for, as SQL
// on the tickets table.
const poolOfTicket = `COALESCE((SELECT r.credit_pool FROM runs r WHERE r.ticket_id=tickets.id AND r.credit_parked<>0 ORDER BY r.seq DESC, r.id DESC LIMIT 1),'')`

// recordCreditPark marks a run that ended parked, with the credit pool its
// failed step waits for, when the step named one.
func recordCreditPark(ctx context.Context, tx querier, runID string, stages []protocol.StageResult) error {
	pool := ""
	for _, stage := range stages {
		if stage.State == RunFailed && stage.CreditPool != "" {
			pool = stage.CreditPool
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE runs SET credit_parked=1,credit_pool=? WHERE id=?`, pool, runID)
	return err
}

// creditPool is the pool a job parked at a credit gate waits for, or empty
// when its step named none.
func (s *Store) creditPool(ctx context.Context, ticketID string) (string, error) {
	var pool string
	err := s.q().QueryRowContext(ctx, `SELECT `+poolOfTicket+` FROM tickets WHERE id=?`, ticketID).Scan(&pool)
	return pool, err
}

// ResumeParked resumes jobs parked for tests that are due to look again, each
// on its own time, and jobs parked for model credit whose credit is due
// back by now, each from the step that ran out. Of the jobs waiting for one
// credit pool, it resumes one and leaves the others parked until that job's
// agent has started, or the job has stopped working without starting one. If
// that job parks again for the pool, the others wait for its new time. A job
// whose step named no pool resumes on its own time. A job whose credit is
// still out when it resumes parks again with the harness's new reset time, so
// an unknown reset is re-checked rather than waited on forever.
func (s *Store) ResumeParked(ctx context.Context, now time.Time) ([]Ticket, error) {
	if now.IsZero() {
		now = s.now()
	}
	held, released, err := s.settleCreditLeads(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.q().QueryContext(ctx, `SELECT id FROM tickets WHERE state=? AND gate_timeout_at IS NOT NULL AND gate_timeout_at<=? AND `+parkedGate+` ORDER BY gate_timeout_at ASC, updated_at ASC, id ASC`, StateWaiting, stamp(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	var resumed []Ticket
	var failures []error
	for _, id := range ids {
		ticket, err := s.Ticket(ctx, id)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if ticket.State != StateWaiting || ticket.Gate == nil || ticket.Gate.TimeoutAt == nil || ticket.Gate.TimeoutAt.After(now) {
			continue
		}
		step, parked := ticket.Gate.ParkedStep()
		if !parked {
			continue
		}
		why := "model credit is due back"
		if strings.HasPrefix(ticket.Gate.Step, TestsGatePrefix) {
			why = "looking at the tests again"
		}
		pool, err := s.creditPool(ctx, id)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if held[pool] {
			continue
		}
		lead := pool != "" && !released[pool]
		if lead {
			// Recorded before the resume, so the job's agent can't start unseen.
			if _, err := s.q().ExecContext(ctx, `INSERT INTO credit_leads(pool,ticket_id,started) VALUES(?,?,0) ON CONFLICT(pool) DO UPDATE SET ticket_id=excluded.ticket_id,started=0`, pool, id); err != nil {
				failures = append(failures, err)
				continue
			}
		}
		updated, err := s.ApproveGate(ctx, id, "machinist", why, step)
		if err != nil {
			if lead {
				if err := s.dropCreditLead(ctx, pool); err != nil {
					failures = append(failures, err)
				}
			}
			if !errors.Is(err, ErrNotWaiting) {
				failures = append(failures, fmt.Errorf("job %s: %w", id, err))
			}
			continue
		}
		held[pool] = lead
		resumed = append(resumed, updated)
	}
	return resumed, errors.Join(failures...)
}

// settleCreditLeads looks at the job resumed first for each pool. It returns
// the pools whose other jobs stay parked behind it, and those whose other
// jobs may all resume now, and forgets every lead that holds no longer.
func (s *Store) settleCreditLeads(ctx context.Context) (held, released map[string]bool, err error) {
	held, released = map[string]bool{}, map[string]bool{}
	rows, err := s.q().QueryContext(ctx, `SELECT pool,ticket_id,started FROM credit_leads`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	type lead struct {
		pool, ticket string
		started      bool
	}
	var leads []lead
	for rows.Next() {
		var l lead
		if err := rows.Scan(&l.pool, &l.ticket, &l.started); err != nil {
			return nil, nil, err
		}
		leads = append(leads, l)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, nil, err
	}
	for _, l := range leads {
		ticket, err := s.Ticket(ctx, l.ticket)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, nil, err
		}
		again := false
		if err == nil && ticket.State == StateWaiting && ticket.Gate != nil && ticket.Gate.TimeoutAt != nil {
			if strings.HasPrefix(ticket.Gate.Step, CreditGatePrefix) {
				pool, err := s.creditPool(ctx, l.ticket)
				if err != nil {
					return nil, nil, err
				}
				again = pool == l.pool
			}
		}
		switch {
		case again:
			// The pool is still out: the others wait for the lead's new time.
			until := stamp(*ticket.Gate.TimeoutAt)
			if _, err := s.q().ExecContext(ctx, `UPDATE tickets SET gate_timeout_at=? WHERE state=? AND gate_step LIKE ? AND gate_timeout_at<? AND `+poolOfTicket+`=?`,
				until, StateWaiting, CreditGatePrefix+"%", until, l.pool); err != nil {
				return nil, nil, err
			}
		case !l.started && ticket.State == StateWorking:
			held[l.pool] = true
			continue
		default:
			released[l.pool] = true
		}
		if err := s.dropCreditLead(ctx, l.pool); err != nil {
			return nil, nil, err
		}
	}
	return held, released, nil
}

func (s *Store) dropCreditLead(ctx context.Context, pool string) error {
	_, err := s.q().ExecContext(ctx, `DELETE FROM credit_leads WHERE pool=?`, pool)
	return err
}
