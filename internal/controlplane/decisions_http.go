package controlplane

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/owainlewis/machinist/internal/tickets"
)

// maxAnswerBytes is the longest answer or reason a decision may carry.
const maxAnswerBytes = 4000

// decideAsk serves POST /api/v1/tickets/{id}/decision: a person's answer to
// what a failed job asks. An approval or an answer runs the job on from where
// it stopped; a rejection leaves it failed, with the reason.
//
// It takes only a signed-in browser session with full access. A bearer token
// is refused, so a script or an agent holding one can't answer for a person.
func (s *Server) decideAsk(w http.ResponseWriter, r *http.Request, tokenName string) {
	if p, ok := principalFromRequest(r); !ok || !p.ViaCookie {
		writeError(w, http.StatusForbidden, errors.New("only a person signed in to the board can answer this, not an API token"))
		return
	}
	var request struct {
		Ask      string `json:"ask"`
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
		Standing bool   `json:"standing"`
	}
	if !decodeJSON(w, r, 16384, &request) {
		return
	}
	reason := strings.TrimSpace(request.Reason)
	if len(reason) > maxAnswerBytes {
		writeError(w, http.StatusBadRequest, fmt.Errorf("an answer is at most %d bytes", maxAnswerBytes))
		return
	}
	id := r.PathValue("id")
	ticket, err := s.store.Ticket(r.Context(), id)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	ask := ticket.Ask
	if ask == nil || ask.ID != request.Ask {
		writeError(w, http.StatusConflict, tickets.ErrAskChanged)
		return
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	decision := tickets.Decision{TicketID: id, Title: ask.Title, Reason: reason, By: actorName, Class: ask.Class, ClassLabel: ask.ClassLabel}
	var note, action string
	switch {
	case request.Decision == "approve" && ask.Kind == tickets.AskProposal:
		if request.Standing && ask.Class == "" {
			writeError(w, http.StatusBadRequest, errors.New("this kind of step is asked every time, so its approval can't stand for the next one"))
			return
		}
		decision.Decision, decision.Commands, decision.Standing = tickets.DecisionApproved, ask.Commands, request.Standing
		note, action = "Approved on the board: "+ask.Title, "ask.approved"
		if reason != "" {
			note += "\n\n" + reason
		}
	case request.Decision == "answer" && reason != "":
		decision.Decision, decision.Class, decision.ClassLabel = tickets.DecisionAnswered, "", ""
		note, action = "Asked: "+ask.Title+"\n\nAnswered on the board: "+reason, "ask.answered"
	case request.Decision == "reject" && ask.Kind == tickets.AskProposal:
		decision.Decision, action = tickets.DecisionRejected, "ask.rejected"
	default:
		writeError(w, http.StatusBadRequest, errors.New("decision must be approve or reject for a proposal, or answer with a reason"))
		return
	}
	from := ask.From
	if note != "" && from != "" {
		if err := s.checkResumeStep(r.Context(), ticket, from); err != nil && !errors.Is(err, tickets.ErrNoCheckpoint) {
			writeTicketError(w, err)
			return
		}
	} else if _, cp, err := s.store.LatestCheckpoint(r.Context(), id); err == nil && s.checkResumeStep(r.Context(), ticket, cp.FailedStep) == nil {
		from = cp.FailedStep // The ask names no step: go on from the one that failed.
	}
	kept, err := s.store.AddDecision(r.Context(), decision)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	if note == "" {
		settled := "Rejected on the board by " + actorName + "."
		if reason != "" {
			settled = "Rejected on the board by " + actorName + ": " + reason
		}
		err = s.store.SettleAsk(r.Context(), id, settled)
	} else if ticket, err = s.store.ResumeAsked(r.Context(), id, actorName, tickets.TouchReply, from, note); err == nil && s.engine != nil {
		s.engine.UnpinBefore(ticket.ID, ticket.UpdatedAt)
	}
	if err != nil {
		if dropErr := s.store.DropDecision(r.Context(), kept.ID); dropErr != nil {
			slog.Error("take back a decision whose job did not start", "job", id, "error", dropErr)
		}
		if errors.Is(err, tickets.ErrNotFailed) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeTicketError(w, err)
		return
	}
	s.audit(r, action, actorID, actorName, id, "succeeded")
	writeJSON(w, http.StatusOK, kept)
}

// standingDecisions lists the approvals that hold for later jobs.
func (s *Server) standingDecisions(w http.ResponseWriter, r *http.Request, _ string) {
	found, err := s.store.StandingDecisions(r.Context())
	if err != nil {
		writeTicketError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"decisions": found})
}

// withdrawDecision stops an approval from holding for later jobs.
func (s *Server) withdrawDecision(w http.ResponseWriter, r *http.Request, tokenName string) {
	id := r.PathValue("id")
	if err := s.store.WithdrawDecision(r.Context(), id); err != nil {
		writeTicketError(w, err)
		return
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "answer.withdrawn", actorID, actorName, id, "succeeded")
	w.WriteHeader(http.StatusNoContent)
}
