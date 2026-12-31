package app

import (
	"context"
	"fmt"
	"strings"
	"testing"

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
