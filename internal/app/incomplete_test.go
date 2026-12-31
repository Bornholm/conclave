package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/conclave/internal/config"
	"github.com/bornholm/conclave/internal/domain"
)

// TestIncompleteReviewDoesNotApprove: a lead that approves on the reports of
// too few reviewers gives a comment, which the CI does not hold as an
// approval to give later.
func TestIncompleteReviewDoesNotApprove(t *testing.T) {
	for _, c := range []struct {
		name            string
		reported, total int
		lead            string
		ci              domain.CheckState
		want            domain.Verdict
		incomplete      bool
	}{
		{"the only reviewer configured", 1, 1, "lead-approving", domain.CheckSuccess, domain.VerdictApprove, false},
		{"half of them", 2, 4, "lead-approving", domain.CheckSuccess, domain.VerdictApprove, false},
		{"one of two", 1, 2, "lead-approving", domain.CheckSuccess, domain.VerdictComment, true},
		{"one of two, CI running", 1, 2, "lead-approving", domain.CheckPending, domain.VerdictComment, true},
		{"two of five", 2, 5, "lead-approving", domain.CheckSuccess, domain.VerdictComment, true},
		{"one of two, without the lead", 1, 2, "exit-1", domain.CheckSuccess, domain.VerdictComment, true},
		{"one of two, changes requested", 1, 2, "lead", domain.CheckSuccess, domain.VerdictRequestChanges, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var agents []config.AgentConfig
			for i := range c.total {
				mode := "approving"
				if i >= c.reported {
					mode = "exit-1"
				}
				agents = append(agents, agentCfg(t, fmt.Sprintf("r%d", i+1), config.RoleReviewer, mode))
			}
			a, _ := newApp(t, append(agents, agentCfg(t, "lead", config.RoleLead, c.lead))...)
			a.Forge.(*fakeForge).checks = []domain.Check{{Name: "test", State: c.ci}}
			res, err := a.Review(context.Background(), ReviewRequest{Number: 7})
			if err != nil {
				t.Fatal(err)
			}
			rv := res.Review
			if rv.Verdict != c.want || rv.HeldByCI != "" {
				t.Errorf("verdict = %s, held = %q, want %s and nothing held", rv.Verdict, rv.HeldByCI, c.want)
			}
			if got := strings.Contains(strings.Join(rv.Warnings, "\n"), "the review is incomplete"); got != c.incomplete {
				t.Errorf("incomplete said = %v, want %v: %v", got, c.incomplete, rv.Warnings)
			}
		})
	}
}

// TestLoopReviewsInFullAfterAnIncompleteReview: the loop submits an incomplete
// review as a comment, holds no approval to give once the CI has passed, waits
// for a new head, and then reviews the whole pull request again: approving on
// the changes since would rest on the one reviewer that read the rest.
func TestLoopReviewsInFullAfterAnIncompleteReview(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "approving"), agentCfg(t, "r2", config.RoleReviewer, "exit-1"),
		agentCfg(t, "lead", config.RoleLead, "approving"))
	f.checks = []domain.Check{{Name: "test", State: domain.CheckPending}}
	var noWait time.Duration
	a.Config.CI.MaxWait = &noWait
	pass := func(want int) loopMark {
		t.Helper()
		if err := a.Loop(context.Background(), LoopRequest{Once: true}); err != nil {
			t.Fatal(err)
		}
		if len(f.reviews[7]) != want {
			t.Fatalf("%d reviews submitted, want %d: %+v", len(f.reviews[7]), want, f.reviews[7])
		}
		m, _ := parseLoopMark(f.reviews[7][want-1].Body)
		return m
	}
	if m := pass(1); m.Verdict != domain.VerdictComment || m.Held != "" || m.Round != 1 {
		t.Errorf("incomplete review: mark %+v", m)
	}
	p, err := os.ReadFile(filepath.Join(a.RunsBase, pass(1).Run, "prompts", "comment-lead.txt"))
	if err != nil || !strings.Contains(string(p), "that the review is incomplete") {
		t.Errorf("the writer is not told the review is incomplete: %v\n%s", err, p)
	}
	f.checks[0].State = domain.CheckSuccess
	pass(1)

	advanceHead(t, a, dir)
	a.Config.Agents[1].Environment["CONCLAVE_TESTAGENT_MODE"] = "approving"
	m := pass(2)
	if m.Verdict != domain.VerdictApprove || m.Round != 2 {
		t.Errorf("complete review: mark %+v", m)
	}
	p, err = os.ReadFile(filepath.Join(a.RunsBase, m.Run, "prompts", "reviewer-r1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PREVIOUS REVIEW", "That review was incomplete", "CHANGES SINCE THE PREVIOUS REVIEW", "DIFF (git diff "} {
		if !strings.Contains(string(p), want) {
			t.Errorf("reviewer prompt lacks %q:\n%s", want, p)
		}
	}
	if lp, _ := os.ReadFile(filepath.Join(a.RunsBase, m.Run, "prompts", "lead.txt")); !strings.Contains(string(lp), "That review was incomplete") {
		t.Errorf("the lead is not told the previous review was incomplete:\n%s", lp)
	}
	for _, unwanted := range []string{"This review is incremental", "starting with the"} {
		if strings.Contains(string(p), unwanted) {
			t.Errorf("reviewer prompt says %q:\n%s", unwanted, p)
		}
	}
}
