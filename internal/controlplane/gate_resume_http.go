package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// errBadResume is a resume call that names no step, an unknown one, or a
// payload it can't carry.
var errBadResume = errors.New("invalid resume call")

// resumeCall is the body of POST /machinist/jobs/{id}/resume: the step to
// resume a job waiting at a gate from, with a payload for it, or the end to
// give the job instead.
type resumeCall struct {
	Step string `json:"step"`
	End  string `json:"end"`
	// Payload is any JSON. The resumed run finds it in protocol.ResumeFile.
	Payload json.RawMessage `json:"payload"`
	Reason  string          `json:"reason"`
}

func (s *Server) resumeJob(w http.ResponseWriter, r *http.Request, tokenName string) {
	s.resumeGateCall(w, r, tokenName, s.writeJob)
}

func (s *Server) resumeTicket(w http.ResponseWriter, r *http.Request, tokenName string) {
	s.resumeGateCall(w, r, tokenName, s.writeTicket)
}

// resumeGateCall is how a system that owns a job's gate (a merge queue, say)
// resumes the job from a step it names, or ends it done or cancelled. It
// resumes a gate that refuses a person's Approve (approve: false), so it
// takes an API token, never a signed-in session. Every call is audited with
// its caller, refused ones too.
func (s *Server) resumeGateCall(w http.ResponseWriter, r *http.Request, tokenName string, write func(http.ResponseWriter, *http.Request, int, tickets.Ticket)) {
	id := r.PathValue("id")
	actorID, actorName := s.actorInfo(r, tokenName)
	refuse := func(status int, err error) {
		s.audit(r, "gate.resume", actorID, actorName, id, "refused", slog.String("reason", err.Error()))
		fmt.Fprintf(s.log, "machinist: job %q: %s's resume call refused: %v\n", id, tokenName, err)
		writeError(w, status, err)
	}
	if !hasBearerHeader(r) {
		refuse(http.StatusForbidden, errors.New("the resume call takes an API token, not a signed-in session"))
		return
	}
	call, err := readResumeCall(w, r)
	if err != nil {
		refuse(http.StatusBadRequest, err)
		return
	}
	ticket, err := s.checkResumeCall(r.Context(), id, call)
	if err == nil {
		ticket, err = s.applyResumeCall(r.Context(), ticket, tokenName, call)
	}
	if err != nil {
		refuse(ticketErrorStatus(err), err)
		return
	}
	if call.End != "" {
		s.audit(r, "gate.ended", actorID, actorName, id, "succeeded", slog.String("end", call.End))
		fmt.Fprintf(s.log, "machinist: job %s: %s ended it %s\n", id, tokenName, call.End)
	} else {
		s.audit(r, "gate.resumed", actorID, actorName, id, "succeeded", slog.String("step", call.Step))
		fmt.Fprintf(s.log, "machinist: job %s: %s resumed it from step %s\n", id, tokenName, call.Step)
	}
	write(w, r, http.StatusOK, ticket)
}

// readResumeCall reads and checks a resume call's body on its own.
func readResumeCall(w http.ResponseWriter, r *http.Request) (resumeCall, error) {
	var call resumeCall
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err == nil {
		err = json.Unmarshal(body, &call)
	}
	if err != nil {
		return call, fmt.Errorf("%w: invalid request body: %v", errBadResume, err)
	}
	call.Step, call.End = strings.TrimSpace(call.Step), strings.TrimSpace(call.End)
	call.Reason = normalizeGateReason(call.Reason)
	if bytes.Equal(bytes.TrimSpace(call.Payload), []byte("null")) {
		call.Payload = nil
	}
	switch {
	case call.Step != "" && call.End != "":
		return call, fmt.Errorf("%w: give step or end, not both", errBadResume)
	case call.Step == "" && call.End == "":
		return call, fmt.Errorf("%w: give step or end", errBadResume)
	case call.End != "" && call.End != tickets.StateDone && call.End != tickets.StateCancelled:
		return call, fmt.Errorf("%w: end must be %q or %q", errBadResume, tickets.StateDone, tickets.StateCancelled)
	case call.End != "" && len(call.Payload) > 0:
		return call, fmt.Errorf("%w: a payload goes with step, not end", errBadResume)
	case len(call.Payload) > protocol.MaxControlFileBytes:
		return call, fmt.Errorf("%w: payload is larger than %d bytes", errBadResume, protocol.MaxControlFileBytes)
	}
	return call, nil
}

// checkResumeCall returns the job a call may resume: one waiting at a gate
// of its pipeline, resumed from a step that comes after that gate.
func (s *Server) checkResumeCall(ctx context.Context, id string, call resumeCall) (tickets.Ticket, error) {
	ticket, err := s.store.Ticket(ctx, id)
	if err != nil {
		return ticket, err
	}
	if ticket.State != tickets.StateWaiting || ticket.Gate == nil || ticket.Gate.Step == "" {
		return ticket, fmt.Errorf("%w: job %s is %s", tickets.ErrNotWaiting, ticket.ID, ticket.State)
	}
	gateStep := ticket.Gate.Step
	if _, credit := ticket.Gate.CreditStep(); credit {
		return ticket, fmt.Errorf("%w: job %s waits for model credit, not at a gate", errGateUnresumable, ticket.ID)
	}
	if call.Step == "" {
		return ticket, nil
	}
	loaded := s.state().factory
	if loaded == nil {
		return ticket, fmt.Errorf("%w: pipeline %q is no longer in the factory", errGateUnresumable, ticket.Agent)
	}
	preset, ok := loaded.Preset(ticket.Agent)
	if !ok {
		return ticket, fmt.Errorf("%w: pipeline %q is no longer in the factory", errGateUnresumable, ticket.Agent)
	}
	gateIdx := presetStepIndex(preset, gateStep)
	if gateIdx < 0 {
		return ticket, fmt.Errorf("%w: gate step %q is no longer in pipeline %q", errGateUnresumable, gateStep, ticket.Agent)
	}
	switch stepIdx := presetStepIndex(preset, call.Step); {
	case stepIdx < 0:
		return ticket, fmt.Errorf("%w: step %q is not in pipeline %q", errBadResume, call.Step, ticket.Agent)
	case stepIdx <= gateIdx:
		return ticket, fmt.Errorf("%w: step %q does not come after gate %q", errBadResume, call.Step, gateStep)
	}
	return ticket, nil
}

// applyResumeCall resumes or ends a job checkResumeCall passed. The store
// refuses it if the job has meanwhile left the gate it was checked at.
func (s *Server) applyResumeCall(ctx context.Context, ticket tickets.Ticket, by string, call resumeCall) (tickets.Ticket, error) {
	if call.End != "" {
		end := tickets.GateEnd{TicketID: ticket.ID, GateStep: ticket.Gate.Step, State: call.End, By: by, Reason: call.Reason}
		if s.engine == nil {
			return s.store.EndGate(ctx, end)
		}
		return s.engine.EndGate(ctx, end)
	}
	resumed, err := s.store.ResumeGate(ctx, tickets.GateResume{
		TicketID: ticket.ID,
		GateStep: ticket.Gate.Step,
		By:       by,
		Reason:   call.Reason,
		NextStep: call.Step,
		Payload:  string(call.Payload),
	})
	if err == nil && s.engine != nil {
		s.engine.UnpinBefore(resumed.ID, resumed.UpdatedAt)
	}
	return resumed, err
}
