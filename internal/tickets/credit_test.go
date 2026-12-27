package tickets

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
)

// creditFixture parks and resumes jobs at credit gates on a clock it moves.
type creditFixture struct {
	t     *testing.T
	store *Store
	now   time.Time
}

func newCreditFixture(t *testing.T) *creditFixture {
	f := &creditFixture{t: t, store: openStore(t), now: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}
	f.store.SetClock(func() time.Time { return f.now })
	return f
}

// park runs the job until its step parks for pool's credit, back at until.
func (f *creditFixture) park(ticket Ticket, pool string, until time.Time) *Claim {
	f.t.Helper()
	claim := claimResumed(f.t, f.store, ticket)
	f.parkRun(claim, pool, until)
	return claim
}

func (f *creditFixture) parkRun(claim *Claim, pool string, until time.Time) {
	f.t.Helper()
	completion := RunCompletion{RunID: claim.Run.ID, Status: RunFailed,
		Stages:     []protocol.StageResult{{Name: "implement", Kind: "step", State: RunFailed, CreditPool: pool, Agents: []protocol.Agent{{Name: "implement", Harness: "claude"}}}},
		Checkpoint: &protocol.Checkpoint{FailedStep: "implement", HeadSHA: "abc"}}
	if _, _, err := f.store.CompleteRun(f.t.Context(), completion, func(Ticket, string) Transition {
		return Transition{State: StateWaiting, Gate: &Gate{Step: CreditGatePrefix + "implement", TimeoutAt: &until}}
	}); err != nil {
		f.t.Fatal(err)
	}
}

// parked makes n jobs parked for pool's credit until the same time.
func (f *creditFixture) parked(pool string, n int, until time.Time) []Ticket {
	f.t.Helper()
	jobs := make([]Ticket, n)
	for i := range jobs {
		jobs[i] = createTicket(f.t, f.store, "api:"+pool+string(rune('a'+i)))
		f.park(jobs[i], pool, until)
		f.now = f.now.Add(time.Second)
	}
	return jobs
}

func (f *creditFixture) resume() []string {
	f.t.Helper()
	resumed, err := f.store.ResumeCreditGates(f.t.Context(), f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	ids := []string{}
	for _, ticket := range resumed {
		ids = append(ids, ticket.ID)
	}
	slices.Sort(ids)
	return ids
}

func (f *creditFixture) wantResumed(tickets ...Ticket) {
	f.t.Helper()
	want := []string{}
	for _, ticket := range tickets {
		want = append(want, ticket.ID)
	}
	slices.Sort(want)
	if got := f.resume(); !slices.Equal(got, want) {
		f.t.Fatalf("resumed %v, want %v", got, want)
	}
}

// print sends a line of the run's step output to the store.
func (f *creditFixture) print(claim *Claim, sequence int64, line string) {
	f.t.Helper()
	raw, err := json.Marshal(protocol.RunEvent{Sequence: sequence, Type: "process.output", Stream: "stdout", Encoding: "base64",
		Data: base64.StdEncoding.EncodeToString([]byte(line + "\n"))})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, _, err := f.store.IngestRunEvents(f.t.Context(), claim.Run.ID, []json.RawMessage{raw}); err != nil {
		f.t.Fatal(err)
	}
}

func TestOneJobResumesFirstAndTheRestOnceItsAgentStarts(t *testing.T) {
	f := newCreditFixture(t)
	until := f.now.Add(time.Hour)
	claude := f.parked("claude", 3, until)
	agy := f.parked("agy", 2, until)
	// A step that named no pool waits for no other job.
	unnamed := f.parked("", 2, until)

	f.now = until
	f.wantResumed(claude[0], agy[0], unnamed[0], unnamed[1])
	f.wantResumed()

	claim := claimResumed(t, f.store, claude[0])
	if claim.Run.ResumeFromStep != "implement" {
		t.Fatalf("resumes from %q, want implement", claim.Run.ResumeFromStep)
	}
	f.print(claim, 1, "▸ Reading the job")
	f.wantResumed()
	f.print(claim, 2, harness.AgentStartLine(harness.Agent{Name: "implement", Harness: "claude"}))
	f.wantResumed(claude[1], claude[2])
}

func TestTheRestResumeWhenTheFirstJobStopsWithoutStartingAnAgent(t *testing.T) {
	for name, stop := range map[string]func(*creditFixture, Ticket){
		"cancelled": func(f *creditFixture, lead Ticket) {
			if _, err := f.store.Cancel(f.t.Context(), lead.ID, "someone"); err != nil {
				f.t.Fatal(err)
			}
		},
		"ended": func(f *creditFixture, lead Ticket) {
			claim := claimResumed(f.t, f.store, lead)
			if _, _, err := f.store.CompleteRun(f.t.Context(), RunCompletion{RunID: claim.Run.ID, Status: RunFailed}, func(Ticket, string) Transition {
				return Transition{State: StateFailed}
			}); err != nil {
				f.t.Fatal(err)
			}
		},
		"waiting at another gate": func(f *creditFixture, lead Ticket) {
			claim := claimResumed(f.t, f.store, lead)
			if _, _, err := f.store.CompleteRun(f.t.Context(), RunCompletion{RunID: claim.Run.ID, Status: RunWaiting}, func(Ticket, string) Transition {
				return Transition{State: StateWaiting, Gate: &Gate{Step: "queue"}}
			}); err != nil {
				f.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCreditFixture(t)
			until := f.now.Add(time.Hour)
			jobs := f.parked("claude", 3, until)
			f.now = until
			f.wantResumed(jobs[0])
			stop(f, jobs[0])
			f.wantResumed(jobs[1], jobs[2])
		})
	}
}

func TestTheRestWaitForTheNewTimeWhenTheFirstJobParksAgain(t *testing.T) {
	f := newCreditFixture(t)
	until := f.now.Add(time.Hour)
	jobs := f.parked("claude", 3, until)
	f.now = until
	f.wantResumed(jobs[0])

	later := until.Add(3 * time.Hour)
	f.park(jobs[0], "claude", later)
	f.wantResumed()
	for _, job := range jobs {
		if at := reload(t, f.store, job.ID).Gate.TimeoutAt; at == nil || !at.Equal(later) {
			t.Fatalf("job %s resumes at %v, want %v", job.ID, at, later)
		}
	}
	// Again one of them goes first.
	f.now = later
	if got := f.resume(); len(got) != 1 {
		t.Fatalf("resumed %v, want one job", got)
	}
}

func TestARunThatEndedAtACreditGateCountsAsParked(t *testing.T) {
	f := newCreditFixture(t)
	jobs := f.parked("claude", 2, f.now.Add(time.Hour))
	failed := createTicket(t, f.store, "api:failed")
	claim := claimResumed(t, f.store, failed)
	if _, _, err := f.store.CompleteRun(t.Context(), RunCompletion{RunID: claim.Run.ID, Status: RunFailed}, func(Ticket, string) Transition {
		return Transition{State: StateFailed}
	}); err != nil {
		t.Fatal(err)
	}

	stats, err := f.store.Stats(t.Context(), 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Runs.Parked != len(jobs) || stats.Runs.Failed != 1 || stats.Runs.Total != 3 || stats.Daily[0].Parked != 2 || stats.Daily[0].Failed != 1 {
		t.Fatalf("runs = %+v, day = %+v", stats.Runs, stats.Daily[0])
	}
	if stats.SuccessRate == nil || *stats.SuccessRate != 0 {
		t.Fatalf("success rate = %v, want 0 of the one finished run", stats.SuccessRate)
	}
	if len(stats.Models) != 1 || stats.Models[0].Failed != 0 || stats.Models[0].PassRate != nil || stats.Models[0].Steps != 2 {
		t.Fatalf("models = %+v", stats.Models)
	}
	usage, err := f.store.Usage(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if day := usage.Days[0]; day.Parked != 2 || day.Failed != 1 {
		t.Fatalf("usage day = %+v", day)
	}
}
