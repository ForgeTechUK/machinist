package harness

import "time"

// TurboEnv, set to 1, says turbo mode was on when the step started. The runner
// sets it; the agent command and the factory's scripts read it.
const TurboEnv = "MACHINIST_TURBO"

// Turbo mode runs on turboTo what would have run on the harness turboFrom: the
// local model is free but slow, and a person sometimes wants the work done
// sooner. The model is Claude Code's alias, so it is the newest Sonnet.
const turboFrom = "pi"

var turboTo = Choice{Harness: "claude", Model: "sonnet"}

// Turbo returns the agent as it runs in turbo mode: Sonnet in the place of
// each choice on pi. An agent with no choice on pi stays as it is. So does one
// whose choices would all be out of credit in turbo mode: pi, slow as it is,
// does more than a job that waits.
func (a Agent) Turbo(seatDir string) Agent {
	fast := a
	swapped := false
	choices := make([]Choice, 0, len(a.Fallbacks)+1)
	for _, choice := range append([]Choice{{Harness: a.Harness, Model: a.Model}}, a.Fallbacks...) {
		if choice.Harness == turboFrom {
			choice, swapped = turboTo, true
		}
		choices = append(choices, choice)
	}
	if !swapped {
		return a
	}
	if a.Harness == turboFrom {
		fast.Program = "" // It names pi's program.
	}
	fast.Harness, fast.Model, fast.Fallbacks = choices[0].Harness, choices[0].Model, choices[1:]
	if back, out := fast.CreditBack(seatDir); out && back.Sub(now()) > time.Minute {
		return a
	}
	return fast
}
