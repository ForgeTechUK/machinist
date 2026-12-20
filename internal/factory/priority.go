package factory

import (
	"fmt"
	"slices"

	"github.com/owainlewis/machinist/internal/runner"
)

// Priority is a pipeline's claim to go first. Runners claim a queued run of a
// priority pipeline, or one resuming from a priority step, before every other
// queued run, oldest first among them. The factory gives it to the work that
// unblocks the merge queue: conflict and queue-fix jobs, and a build resumed
// from its queue fix steps.
//
//	priority:
//	  all: true            # every run of this pipeline
//	  from: [fix-1, fix-2] # or only runs that resume from these steps
type Priority struct {
	All  bool     `json:"all,omitempty"`
	From []string `json:"from,omitempty"`
}

// Runs at the default rank and at the priority rank.
const (
	RankDefault  = 0
	RankPriority = 1
)

// Rank is the claim order of a run of this pipeline that resumes from
// resumeFromStep ("" for a run from the start): higher goes first.
func (p Priority) Rank(resumeFromStep string) int {
	if p.All || (resumeFromStep != "" && slices.Contains(p.From, resumeFromStep)) {
		return RankPriority
	}
	return RankDefault
}

func (p *Priority) clone() *Priority {
	if p == nil {
		return nil
	}
	return &Priority{All: p.All, From: slices.Clone(p.From)}
}

func (p *Priority) value() Priority {
	if p == nil {
		return Priority{}
	}
	return *p.clone()
}

// validate checks that every step priority.from names is one of steps, so a
// renamed step can't silently drop its priority.
func (p *Priority) validate(steps []runner.Step) error {
	if p == nil {
		return nil
	}
	for _, name := range p.From {
		if !slices.ContainsFunc(steps, func(s runner.Step) bool { return s.Name == name }) {
			return fmt.Errorf("priority.from names %q, which is not a step", name)
		}
	}
	return nil
}
