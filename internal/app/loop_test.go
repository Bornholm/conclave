package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/conclave/internal/config"
	"github.com/bornholm/conclave/internal/domain"
)

const loopUser = "me"

func (f *fakeForge) CurrentUser(context.Context) (string, error) { return loopUser, nil }

func (f *fakeForge) ListOpenPullRequests(context.Context, domain.Repository) ([]domain.PullRequest, error) {
	return append([]domain.PullRequest{*f.pr}, f.others...), nil
}

func (f *fakeForge) ListReviews(_ context.Context, _ domain.Repository, n int64) ([]domain.ForgeReview, error) {
	if n == f.pr.Number && f.onReviews != nil {
		if err := f.onReviews(); err != nil {
			return nil, err
		}
	}
	return f.reviews[n], nil
}

func (f *fakeForge) SubmitReview(_ context.Context, _ domain.Repository, n int64, sha string, verdict domain.Verdict, body string) error {
	if f.submitErrs > 0 {
		f.submitErrs--
		return errors.New("502 Bad Gateway")
	}
	if f.reviews == nil {
		f.reviews = map[int64][]domain.ForgeReview{}
	}
	f.reviews[n] = append(f.reviews[n], domain.ForgeReview{Author: loopUser, State: string(verdict), Body: body, CommitSHA: sha,
		SubmittedAt: fmt.Sprintf("2026-01-01T00:00:%02dZ", len(f.reviews[n]))})
	return nil
}

func TestDecideLoop(t *testing.T) {
	pr := domain.PullRequest{Number: 1, Author: "alice", State: "open", Head: domain.RepositoryRef{SHA: "h2"}}
	mark := func(round int, head string, v domain.Verdict) string {
		return "Text.\n\n" + loopMark{Round: round, Head: head, Run: "run", Verdict: v}.String()
	}
	draft := pr
	draft.State = "draft"
	own := pr
	own.Author = "Me"
	for _, c := range []struct {
		name      string
		pr        domain.PullRequest
		reviews   []domain.ForgeReview
		skip      string
		round     int
		maxRounds int
		include   bool
		followed  bool
	}{
		{name: "new", pr: pr, round: 1},
		{name: "own", pr: own, skip: "opened by the authenticated user"},
		{name: "draft", pr: draft, skip: "draft"},
		{name: "reviewed by someone", pr: pr, reviews: []domain.ForgeReview{{Author: "bob", State: "commented"}}, skip: loopSkipReviewed},
		{name: "reviewed by the user by hand", pr: pr, reviews: []domain.ForgeReview{{Author: "me", Body: "LGTM"}}, skip: loopSkipReviewed},
		{name: "a mark in someone else's review", pr: pr, reviews: []domain.ForgeReview{{Author: "bob", Body: mark(1, "h1", domain.VerdictComment)}}, skip: loopSkipReviewed},
		{name: "reviewed by hand, included", pr: pr, reviews: []domain.ForgeReview{{Author: "me", Body: "LGTM"}}, include: true, round: 1},
		{name: "included, then followed", pr: pr, reviews: []domain.ForgeReview{{Author: "bob"}, {Author: "me", Body: mark(1, "h1", domain.VerdictRequestChanges)}}, include: true, round: 2},
		{name: "included draft", pr: draft, include: true, skip: "draft"},
		{name: "included own", pr: own, include: true, skip: "opened by the authenticated user"},
		{name: "followed", pr: pr, reviews: []domain.ForgeReview{{Author: "me", Body: mark(1, "h2", domain.VerdictRequestChanges)}}, skip: "no change since the last round", followed: true},
		{name: "new head", pr: pr, reviews: []domain.ForgeReview{{Author: "me", Body: mark(1, "h1", domain.VerdictRequestChanges)}, {Author: "bob"}}, round: 2},
		{name: "same head", pr: pr, reviews: []domain.ForgeReview{{Author: "me", Body: mark(1, "h2", domain.VerdictRequestChanges)}}, skip: "no change since the last round"},
		{name: "approved", pr: pr, reviews: []domain.ForgeReview{{Author: "me", Body: mark(1, "h1", domain.VerdictApprove)}}, skip: "approved"},
		{name: "marks listed newest first", pr: pr, reviews: []domain.ForgeReview{{Author: "me", Body: mark(2, "h1", domain.VerdictComment)}, {Author: "me", Body: mark(1, "h0", domain.VerdictComment)}}, round: 3},
		{name: "rounds done", pr: pr, reviews: []domain.ForgeReview{{Author: "me", Body: mark(1, "h1", domain.VerdictComment)}, {Author: "me", Body: mark(2, "h0", domain.VerdictComment)}}, maxRounds: 2, skip: "2 rounds done"},
	} {
		maxRounds := c.maxRounds
		if maxRounds == 0 {
			maxRounds = 3
		}
		d := decideLoop(c.pr, loopUser, c.reviews, maxRounds, c.include)
		if d.Skip != c.skip || (c.skip == "" && d.Round != c.round) || (c.followed && !d.Followed) || (c.round == 1 && d.Followed) {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

// TestDecideLoopReopenedByHand: changes the user requests by hand after the
// loop approved take the approval back, and the next head starts a new cycle.
func TestDecideLoopReopenedByHand(t *testing.T) {
	pr := domain.PullRequest{Number: 1, Author: "alice", State: "open", Head: domain.RepositoryRef{SHA: "h3"}}
	at := func(minute int) string { return fmt.Sprintf("2026-01-01T00:%02d:00Z", minute) }
	mark := func(minute int, m loopMark) domain.ForgeReview {
		m.Run = "run"
		return domain.ForgeReview{Author: "me", Body: m.String(), CommitSHA: m.Head, SubmittedAt: at(minute)}
	}
	hand := func(minute int, author, state, head string) domain.ForgeReview {
		return domain.ForgeReview{Author: author, State: state, Body: "By hand.", CommitSHA: head, SubmittedAt: at(minute)}
	}
	approved := mark(10, loopMark{Round: 4, Head: "h1", Verdict: domain.VerdictApprove})
	held := func(head string) domain.ForgeReview {
		return mark(10, loopMark{Round: 1, Head: head, Verdict: domain.VerdictComment, Held: domain.VerdictApprove})
	}
	byHand := func(head string) domain.ForgeReview {
		return mark(30, loopMark{Round: 3, Head: head, Verdict: domain.VerdictComment, ByHand: true})
	}
	request := hand(20, "me", "changes_requested", "h2")
	untimed := request
	untimed.SubmittedAt = ""
	for _, c := range []struct {
		name         string
		reviews      []domain.ForgeReview
		skip         string
		cycle, round int
		previous     bool
	}{
		{name: "requested after the approval", reviews: []domain.ForgeReview{approved, request}, cycle: 1, round: 1},
		{name: "listed newest first", reviews: []domain.ForgeReview{request, approved}, cycle: 1, round: 1},
		{name: "requested before the approval", reviews: []domain.ForgeReview{hand(5, "me", "changes_requested", "h1"), approved}, skip: "approved"},
		{name: "no new head since", reviews: []domain.ForgeReview{approved, hand(20, "me", "changes_requested", "h3")}, skip: loopSkipByHand},
		{name: "requested on an older head than the approved one", reviews: []domain.ForgeReview{mark(10, loopMark{Round: 1, Head: "h3", Verdict: domain.VerdictApprove}), request}, skip: loopSkipByHand},
		{name: "approved by hand since", reviews: []domain.ForgeReview{approved, request, hand(30, "me", "approved", "h2")}, skip: "approved"},
		{name: "commented by hand since", reviews: []domain.ForgeReview{approved, request, hand(30, "me", "commented", "h3")}, cycle: 1, round: 1},
		{name: "only commented by hand", reviews: []domain.ForgeReview{approved, hand(20, "me", "commented", "h2")}, skip: "approved"},
		{name: "requested by someone else", reviews: []domain.ForgeReview{approved, hand(20, "bob", "changes_requested", "h2")}, skip: "approved"},
		{name: "requested in the second of the approval", reviews: []domain.ForgeReview{approved, hand(10, "me", "changes_requested", "h2")}, cycle: 1, round: 1},
		{name: "no time to compare", reviews: []domain.ForgeReview{approved, untimed}, skip: "approved"},
		{name: "held approval, same head", reviews: []domain.ForgeReview{held("h3"), hand(20, "me", "changes_requested", "h3")}, skip: loopSkipByHand},
		{name: "held approval, new head", reviews: []domain.ForgeReview{held("h1"), request}, cycle: 1, round: 1},
		{name: "the new cycle goes on", reviews: []domain.ForgeReview{approved, request, mark(30, loopMark{Cycle: 1, Round: 1, Head: "h2", Verdict: domain.VerdictRequestChanges})}, cycle: 1, round: 2, previous: true},
		{name: "the new cycle approved", reviews: []domain.ForgeReview{mark(30, loopMark{Cycle: 1, Round: 1, Head: "h2", Verdict: domain.VerdictApprove}), approved, request}, skip: "approved"},
		{name: "reopened again", reviews: []domain.ForgeReview{approved, request, mark(30, loopMark{Cycle: 1, Round: 2, Head: "h2", Verdict: domain.VerdictApprove}), hand(40, "me", "changes_requested", "h2")}, cycle: 2, round: 1},
		{name: "requested during the review", reviews: []domain.ForgeReview{request, byHand("h2")}, cycle: 1, round: 1},
		{name: "requested during the review, no new head", reviews: []domain.ForgeReview{request, byHand("h3")}, skip: loopSkipByHand},
		{name: "requested during the review, approved by hand since", reviews: []domain.ForgeReview{request, byHand("h2"), hand(40, "me", "approved", "h2")}, skip: "approved"},
		{name: "requested during the review, dismissed since", reviews: []domain.ForgeReview{hand(20, "me", "dismissed", "h2"), byHand("h2")}, round: 4, previous: true},
		{name: "rounds done without an approval", reviews: []domain.ForgeReview{mark(10, loopMark{Round: 3, Head: "h1", Verdict: domain.VerdictRequestChanges}), request}, skip: "3 rounds done"},
	} {
		d := decideLoop(pr, loopUser, c.reviews, max(3, c.round), false)
		if d.Skip != c.skip || d.Cycle != c.cycle || d.Round != c.round || (d.Previous != nil) != c.previous || d.Release || !d.Followed {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

// TestLoopStartsOverAfterChangesRequestedByHand runs the whole cycle: approved
// by the loop, changes requested by hand, then a push.
func TestLoopStartsOverAfterChangesRequestedByHand(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "approving"), agentCfg(t, "lead", config.RoleLead, "approving"))
	a.Config.Loop.MaxRounds = 1
	ctx := context.Background()
	pass := func(want int, when string) {
		t.Helper()
		if err := a.Loop(ctx, LoopRequest{Once: true}); err != nil {
			t.Fatal(err)
		}
		if len(f.reviews[7]) != want {
			t.Fatalf("%s: %d reviews, want %d: %+v", when, len(f.reviews[7]), want, f.reviews[7])
		}
	}
	pass(1, "first round")
	f.reviews[7] = append(f.reviews[7], domain.ForgeReview{Author: loopUser, State: "changes_requested", Body: "Please fix.", CommitSHA: f.pr.Head.SHA, SubmittedAt: "2026-01-01T00:00:01Z"})
	pass(2, "changes requested by hand, same head")
	advanceHead(t, a, dir)
	pass(3, "new head")
	m, ok := parseLoopMark(f.reviews[7][2].Body)
	if !ok || m.Cycle != 1 || m.Round != 1 || m.Head != f.pr.Head.SHA {
		t.Errorf("mark: %+v", m)
	}
	// The new cycle approved: the pull request is left alone again, whatever
	// is pushed.
	f.pr.Head.SHA = "another"
	pass(3, "approved again")
}

// requestByHand has the user request changes by hand when the loop lists the
// reviews for the nth time.
func requestByHand(f *fakeForge, nth int) {
	calls := 0
	f.onReviews = func() error {
		if calls++; calls == nth {
			f.reviews[7] = append(f.reviews[7], domain.ForgeReview{Author: loopUser, State: "changes_requested", Body: "Please fix.", CommitSHA: f.pr.Head.SHA,
				SubmittedAt: fmt.Sprintf("2026-01-01T00:00:%02dZ", len(f.reviews[7]))})
		}
		return nil
	}
}

// TestLoopDoesNotApproveOverChangesRequestedMeanwhile: changes requested by
// hand while the review runs, while its comment is written or while it waits
// to be submitted again. An approval given after would override them, and
// hide them from the next passes.
func TestLoopDoesNotApproveOverChangesRequestedMeanwhile(t *testing.T) {
	for _, c := range []struct {
		name string
		// nth is the listing the request shows in: 1 decides, 2 precedes the
		// comment, 3 the submission.
		nth        int
		submitErrs int
		notice     bool
	}{
		{name: "during the review", nth: 2},
		{name: "while the comment is written", nth: 3, notice: true},
		// 4 is the listing of the next pass.
		{name: "before the submission is tried again", nth: 4, submitErrs: 1, notice: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "approving"), agentCfg(t, "lead", config.RoleLead, "approving"))
			f.submitErrs = c.submitErrs
			requestByHand(f, c.nth)
			l, ctx := newLoop(a, f), context.Background()
			for range 1 + c.submitErrs {
				if err := l.pass(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if len(f.reviews[7]) != 2 {
				t.Fatalf("reviews: %+v", f.reviews[7])
			}
			rv := f.reviews[7][1]
			m, ok := parseLoopMark(rv.Body)
			if !ok || rv.State != string(domain.VerdictComment) || m.Verdict != domain.VerdictComment || !m.ByHand || strings.HasPrefix(rv.Body, byHandNotice) != c.notice {
				t.Errorf("submitted: %+v", rv)
			}
			if !c.notice {
				prompt, _ := os.ReadFile(filepath.Join(a.RunsBase, m.Run, "prompts", "comment-lead.txt"))
				if !strings.Contains(string(prompt), "that request stands") {
					t.Errorf("the writer is not told: %s", prompt)
				}
			}
			// Left alone until a push, then taken up in a new cycle.
			if err := l.pass(ctx); err != nil {
				t.Fatal(err)
			}
			if len(f.reviews[7]) != 2 {
				t.Fatalf("reviewed again an unchanged head: %+v", f.reviews[7])
			}
			advanceHead(t, a, dir)
			if err := l.pass(ctx); err != nil {
				t.Fatal(err)
			}
			if len(f.reviews[7]) != 3 {
				t.Fatalf("the new head is not reviewed: %+v", f.reviews[7])
			}
			if m, _ := parseLoopMark(f.reviews[7][2].Body); m.Cycle != 1 || m.Round != 1 || m.Verdict != domain.VerdictApprove {
				t.Errorf("new cycle: %+v", m)
			}
		})
	}
}

// TestLoopDoesNotApproveWithoutTheReviews: an approval waits until the loop
// can tell whether changes were requested meanwhile.
func TestLoopDoesNotApproveWithoutTheReviews(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "approving"), agentCfg(t, "lead", config.RoleLead, "approving"))
	calls := 0
	f.onReviews = func() error {
		// The first pass decides, then fails before the comment and before
		// the submission. The next ones decide, then fail again, more times
		// than the refusals the loop puts up with.
		if calls++; calls == 2 || calls == 3 || calls > 3 && calls <= 3+2*loopMaxFailures && calls%2 == 1 {
			return errors.New("502 Bad Gateway")
		}
		return nil
	}
	l, ctx := newLoop(a, f), context.Background()
	for range 1 + loopMaxFailures {
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
		if len(f.reviews[7]) != 0 || len(l.unsent) != 1 || len(l.failures) != 0 {
			t.Fatalf("approved without the reviews, or given up: %+v, failures %+v", f.reviews[7], l.failures)
		}
	}
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 1 || f.reviews[7][0].State != string(domain.VerdictApprove) || runs(t, a) != 1 {
		t.Errorf("not submitted on the next pass: %+v", f.reviews[7])
	}
}

func TestParseLoopMark(t *testing.T) {
	m := loopMark{Round: 2, Head: "abc", Run: "r", Verdict: domain.VerdictComment}
	got, ok := parseLoopMark("body " + loopMark{Round: 1, Head: "old"}.String() + "\n" + m.String())
	if !ok || got != m {
		t.Errorf("got %+v %v", got, ok)
	}
	for _, body := range []string{"", "<!-- conclave-loop {} -->", "<!-- conclave-loop {\"round\":1} -->", "<!-- conclave-loop nope -->"} {
		if _, ok := parseLoopMark(body); ok {
			t.Errorf("%q: accepted", body)
		}
	}
}

func newLoopApp(t *testing.T, agents ...config.AgentConfig) (*App, *fakeForge, string) {
	t.Helper()
	a, dir := newApp(t, agents...)
	f := a.Forge.(*fakeForge)
	// Already reviewed by someone, and opened by the user: both left alone.
	f.others = []domain.PullRequest{
		{Number: 8, Author: "bob", State: "open", Head: domain.RepositoryRef{SHA: "x"}},
		{Number: 9, Author: loopUser, State: "open", Head: domain.RepositoryRef{SHA: "y"}},
	}
	f.reviews = map[int64][]domain.ForgeReview{8: {{Author: "carol", State: "approved"}}}
	return a, f, dir
}

func TestLoopReviewsAndFollowsUp(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	ctx := context.Background()
	if err := a.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	reviews := f.reviews[7]
	if len(reviews) != 1 || len(f.reviews[8]) != 1 || len(f.reviews[9]) != 0 {
		t.Fatalf("reviews: %+v", f.reviews)
	}
	first := reviews[0]
	m, ok := parseLoopMark(first.Body)
	if !ok || m.Round != 1 || m.Head != f.pr.Head.SHA || m.Verdict != domain.VerdictRequestChanges || first.State != "request_changes" || first.CommitSHA != f.pr.Head.SHA {
		t.Errorf("first review: %+v mark=%+v", first, m)
	}
	if !strings.HasPrefix(first.Body, "Commentaire en français. Verdict request_changes, round 1/3.") || strings.Contains(first.Body, "Follow-up") {
		t.Errorf("first comment: %q", first.Body)
	}
	if _, err := os.Stat(filepath.Join(a.RunsBase, m.Run, "final", "comment.md")); err != nil {
		t.Errorf("the comment is not kept with the run: %v", err)
	}

	// Nothing moved: nothing to do.
	if err := a.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 1 {
		t.Fatalf("reviewed again an unchanged head: %d reviews", len(f.reviews[7]))
	}

	// A new head: the second round is incremental, and weighs what was said
	// on the pull request since the first.
	advanceHead(t, a, dir)
	if err := a.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 2 {
		t.Fatalf("no second round: %+v", f.reviews[7])
	}
	second := f.reviews[7][1]
	m2, _ := parseLoopMark(second.Body)
	if m2.Round != 2 || m2.Head != f.pr.Head.SHA || !strings.Contains(second.Body, "round 2/3. Follow-up.") {
		t.Errorf("second review: %q", second.Body)
	}
	prev, err := os.ReadFile(filepath.Join(a.RunsBase, m2.Run, "context", "previous-review.json"))
	if err != nil || !strings.Contains(string(prev), m.Run) || !strings.Contains(string(prev), "maint (comment, 2026-01-01T00:01:00Z)") {
		t.Errorf("the second round is not measured against the first, with the responses: %s %v", prev, err)
	}
}

func TestLoopLastRoundAndApproval(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	a.Config.Loop.MaxRounds = 1
	ctx := context.Background()
	if err := a.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 1 || !strings.Contains(f.reviews[7][0].Body, "Last round.") {
		t.Fatalf("the last round does not say so: %+v", f.reviews[7])
	}
	advanceHead(t, a, dir)
	if err := a.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 1 {
		t.Errorf("reviewed past loop.max_rounds")
	}

	// An approval is submitted as one, and ends the loop on the pull request.
	b, g, dir2 := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "approving"), agentCfg(t, "lead", config.RoleLead, "approving"))
	if err := b.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	if len(g.reviews[7]) != 1 || g.reviews[7][0].State != "approve" || strings.Contains(g.reviews[7][0].Body, "Last round.") {
		t.Fatalf("approval: %+v", g.reviews[7])
	}
	advanceHead(t, b, dir2)
	if err := b.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	if len(g.reviews[7]) != 1 {
		t.Errorf("reviewed again an approved pull request")
	}
}

func TestLoopPublishesTheReviewWhenTheWriterFails(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"),
		agentCfg(t, "w", config.RoleReviewer, "exit-1"))
	// w fails as a reviewer too, which the review survives.
	a.Config.Loop.Writer = "w"
	if err := a.Loop(context.Background(), LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 1 || !strings.Contains(f.reviews[7][0].Body, "## Conclave review") {
		t.Errorf("fallback: %+v", f.reviews[7])
	}
	// How the review was produced stays in the run directory.
	m, _ := parseLoopMark(f.reviews[7][0].Body)
	if body := strings.Replace(f.reviews[7][0].Body, m.String(), "", 1); strings.Contains(body, "_Run `") || strings.Contains(body, "**Models:**") || strings.Contains(body, "r1") {
		t.Errorf("the fallback says how it was produced: %s", body)
	}
}

func TestLoopDryRun(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	var out bytes.Buffer
	if err := a.Loop(context.Background(), LoopRequest{DryRun: true, Out: &out}); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 0 || !strings.Contains(out.String(), "pull request #7, round 1, verdict request_changes, not submitted") || !strings.Contains(out.String(), "Commentaire en français") {
		t.Errorf("dry run: submitted=%d out=%s", len(f.reviews[7]), out.String())
	}
}

// runs counts the review runs under the runs base.
func runs(t *testing.T, a *App) int {
	t.Helper()
	entries, _ := os.ReadDir(a.RunsBase)
	return len(entries)
}

func newLoop(a *App, f *fakeForge) *loop {
	return &loop{app: a, forge: f, reviewer: f, me: loopUser, runsBase: a.RunsBase, failures: map[int64]loopFailure{}, unsent: map[int64]loopSubmission{}, skipped: map[int64]string{}, include: map[int64]bool{}, unheeded: map[int64]string{}, waiting: map[int64]ciWait{}, now: time.Now}
}

func TestLoopRetriesASubmissionWithoutReviewingAgain(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	f.submitErrs = 1
	ctx := context.Background()
	l := newLoop(a, f)
	for range 3 {
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.reviews[7]) != 1 || runs(t, a) != 1 {
		t.Fatalf("submitted=%d runs=%d: the review was not kept for the next passes", len(f.reviews[7]), runs(t, a))
	}
	// A review left unsubmitted when the head moves is dropped: the new head
	// gets a review of its own.
	f.submitErrs = 1
	advanceHead(t, a, dir)
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	// One more commit on the feature branch.
	for _, args := range [][]string{{"checkout", "-q", "feature"}, {"commit", "-q", "--allow-empty", "-m", "again"}, {"checkout", "-q", "main"}} {
		git := exec.Command("git", append([]string{"-C", dir}, args...)...)
		git.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	head, _ := exec.Command("git", "-C", dir, "rev-parse", "feature").Output()
	f.pr.Head.SHA = strings.TrimSpace(string(head))
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	m, _ := parseLoopMark(f.reviews[7][len(f.reviews[7])-1].Body)
	if runs(t, a) != 3 || len(f.reviews[7]) != 2 || m.Head != f.pr.Head.SHA {
		t.Errorf("runs=%d submitted=%d mark=%+v", runs(t, a), len(f.reviews[7]), m)
	}
}

func TestLoopGivesUpAHeadAfterTwoFailures(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "exit-1"), agentCfg(t, "lead", config.RoleLead, "valid"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := newLoop(a, f)
	for range 3 {
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := runs(t, a); n != loopMaxFailures {
		t.Fatalf("%d reviews of a head that keeps failing, want %d", n, loopMaxFailures)
	}
	advanceHead(t, a, dir)
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n := runs(t, a); n != loopMaxFailures+1 {
		t.Errorf("a new head is not tried: %d runs", n)
	}
	if len(f.reviews[7]) != 0 {
		t.Errorf("a failed review was submitted")
	}
}

func TestLoopFullReviewWhenThePreviousRunIsMissing(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	ctx := context.Background()
	if err := a.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	m, _ := parseLoopMark(f.reviews[7][0].Body)
	if err := os.RemoveAll(filepath.Join(a.RunsBase, m.Run)); err != nil {
		t.Fatal(err)
	}
	advanceHead(t, a, dir)
	if err := a.Loop(ctx, LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	m2, _ := parseLoopMark(f.reviews[7][1].Body)
	if m2.Round != 2 {
		t.Errorf("round: %+v", m2)
	}
	if _, err := os.Stat(filepath.Join(a.RunsBase, m2.Run, "context", "previous-review.json")); err == nil {
		t.Error("the review was incremental against a run that is not there")
	}
	l := &loop{runsBase: a.RunsBase}
	for _, id := range []string{"../" + m2.Run, "a/b", ".", "..", "", m2.Run + "/../" + m2.Run} {
		if l.hasRun(id) {
			t.Errorf("%q accepted as a run id", id)
		}
	}
	if !l.hasRun(m2.Run) {
		t.Error("the run is not found")
	}
}

func TestLoopRejectsACommentThatDropsAFinding(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"),
		agentCfg(t, "w", config.RoleReviewer, "writer-drops"))
	a.Config.Loop.Writer = "w"
	a.Config.Loop.MaxCommentBytes = 400
	if err := a.Loop(context.Background(), LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	body := f.reviews[7][0].Body
	m, ok := parseLoopMark(body)
	if !strings.HasPrefix(body, "Automatic review 1 of at most 3.\n\n## Conclave review") || !ok || len(body) > 400 {
		t.Errorf("a comment without the high finding was published, or the fallback is not capped, mark included: %d bytes %q", len(body), body)
	}
	// The run keeps what the author read, and the comment turned down. A
	// dry run, which submits nothing, writes no comment.md.
	published, _ := os.ReadFile(filepath.Join(a.RunsBase, m.Run, "final", "comment.md"))
	rejected, _ := os.ReadFile(filepath.Join(a.RunsBase, m.Run, "final", "comment-rejected.md"))
	if string(published) != body || !strings.Contains(string(rejected), "Commentaire en français") {
		t.Errorf("published %q, rejected %q", published, rejected)
	}
}

func TestLoopDryRunLabelsNothing(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	a.Config.Review.RunningLabel = "conclave/running"
	if err := a.Loop(context.Background(), LoopRequest{DryRun: true, Out: &bytes.Buffer{}}); err != nil {
		t.Fatal(err)
	}
	if len(f.labelEvents) != 0 || a.Config.Review.RunningLabel != "conclave/running" {
		t.Errorf("label events %v, label %q", f.labelEvents, a.Config.Review.RunningLabel)
	}
}

func TestLoopSubmitsAnUnsentReviewDespiteAReviewSubmittedMeanwhile(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	f.submitErrs = 1
	ctx := context.Background()
	l := newLoop(a, f)
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	f.reviews[7] = append(f.reviews[7], domain.ForgeReview{Author: "carol", State: "commented", SubmittedAt: "2026-01-01T00:00:30Z"})
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 2 || f.reviews[7][1].Author != loopUser || runs(t, a) != 1 {
		t.Errorf("reviews=%+v runs=%d", f.reviews[7], runs(t, a))
	}
}

func TestLoopGivesUpASubmissionTheForgeKeepsRefusing(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	f.submitErrs = 100
	ctx := context.Background()
	l := newLoop(a, f)
	for range 4 {
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// One review, two refusals, then nothing until a new head.
	if f.submitErrs != 100-loopMaxFailures || runs(t, a) != 1 || len(l.unsent) != 0 {
		t.Errorf("submissions tried=%d runs=%d unsent=%d", 100-f.submitErrs, runs(t, a), len(l.unsent))
	}
	if matches, _ := filepath.Glob(filepath.Join(a.RunsBase, "*", "final", "comment.md")); len(matches) != 0 {
		t.Errorf("a comment that never reached the forge is kept as read: %v", matches)
	}
	// A pull request closed with a review unsent drops it.
	b, g, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	g.submitErrs = 1
	m := newLoop(b, g)
	if err := m.pass(ctx); err != nil || len(m.unsent) != 1 {
		t.Fatalf("unsent=%d %v", len(m.unsent), err)
	}
	g.pr.Number = 70
	if err := m.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.unsent[7]; ok {
		t.Error("the review of a closed pull request is kept")
	}
}

func TestMissingFindings(t *testing.T) {
	review := &domain.ConsolidatedReview{Findings: []domain.ConsolidatedFinding{
		{Severity: domain.SeverityHigh, File: "a.go"},
		{Severity: domain.SeverityMedium, File: "b.go"},
		{Severity: domain.SeverityMedium, File: "b.go"},
		{Severity: domain.SeverityLow, File: "c.go"},
		{Severity: domain.SeverityCritical, File: "d.go", OutOfScope: true},
	}}
	if got := missingFindings(review, "Voir a.go:3.", domain.SeverityMedium); len(got) != 1 || got[0] != "b.go" {
		t.Errorf("missing: %v", got)
	}
	if got := missingFindings(review, "Voir b.go.", domain.SeverityMedium); len(got) != 1 || got[0] != "a.go" {
		t.Errorf("a high finding left out: %v", got)
	}
	// A low finding requests changes from low: the comment keeps it too.
	if got := missingFindings(review, "Voir a.go, b.go.", domain.SeverityLow); len(got) != 1 || got[0] != "c.go" {
		t.Errorf("a low finding left out: %v", got)
	}
}

func TestLoopDropsAnUnsentReviewOnADraftOrOnceTheForgeHasIt(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		change func(f *fakeForge, mark loopMark)
	}{
		{"draft", func(f *fakeForge, _ loopMark) { f.pr.State = "draft" }},
		// The refusal was not one: the forge holds the review.
		{"held", func(f *fakeForge, m loopMark) {
			f.reviews[7] = append(f.reviews[7], domain.ForgeReview{Author: loopUser, Body: m.String(), SubmittedAt: "2026-01-01T00:00:10Z"})
		}},
	} {
		a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
		f.submitErrs = 1
		l := newLoop(a, f)
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
		c.change(f, l.unsent[7].mark)
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok := l.unsent[7]; ok || runs(t, a) != 1 || len(f.reviews[7]) > 1 {
			t.Errorf("%s: unsent=%v runs=%d reviews=%d", c.name, ok, runs(t, a), len(f.reviews[7]))
		}
	}
}

type discussionForge struct {
	*fakeForge
	discussion []domain.Comment
}

func (f discussionForge) ListDiscussion(context.Context, domain.Repository, int64, int) ([]domain.Comment, error) {
	return f.discussion, nil
}

func TestLoopResponsesKeepTheNewestWithinTheCap(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	a.Config.Review.Limits.MaxCommentBytes = 300
	l := newLoop(a, f)
	l.forge = discussionForge{f, []domain.Comment{
		{Kind: "comment", Author: "alice", CreatedAt: "2026-01-01T00:00:00Z", Body: "before the round"},
		{Kind: "comment", Author: "alice", CreatedAt: "2026-01-02T00:00:00Z", Body: strings.Repeat("old ", 200)},
		{Kind: "comment", Author: loopUser, CreatedAt: "2026-01-03T00:00:00Z", Body: "mine"},
		{Kind: "comment", Author: "alice", CreatedAt: "2026-01-04T00:00:00Z", Body: "newest answer"},
	}}
	got := l.responses(context.Background(), 7, "2026-01-01T12:00:00Z")
	if !strings.Contains(got, "newest answer") || strings.Contains(got, "before the round") || strings.Contains(got, "mine") ||
		!strings.HasPrefix(got, "alice (comment, 2026-01-02") || len(got) > 300 {
		t.Errorf("%d bytes:\n%s", len(got), got)
	}
	// A long newest answer does not crowd out the older one.
	l.forge = discussionForge{f, []domain.Comment{
		{Kind: "comment", Author: "alice", CreatedAt: "2026-01-02T00:00:00Z", Body: "first answer"},
		{Kind: "comment", Author: "alice", CreatedAt: "2026-01-04T00:00:00Z", Body: strings.Repeat("long ", 200)},
	}}
	if got := l.responses(context.Background(), 7, "2026-01-01T12:00:00Z"); !strings.Contains(got, "first answer") || !strings.Contains(got, "long long") {
		t.Errorf("a long answer crowds out the others:\n%s", got)
	}
	l.forge = discussionForge{f, []domain.Comment{{Kind: "comment", Author: "alice", CreatedAt: "2026-01-04T00:00:00Z", Body: "newest answer"}}}
	// A previous round without a time opens the window.
	if got := l.responses(context.Background(), 7, ""); !strings.Contains(got, "newest answer") {
		t.Errorf("open window: %s", got)
	}
}

func TestLoopChecksTheCommentAsItIsPublished(t *testing.T) {
	// The finding's file is past the cap: once cut, the comment drops it.
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"),
		agentCfg(t, "w", config.RoleReviewer, "writer-long"))
	a.Config.Loop.Writer = "w"
	a.Config.Loop.MaxCommentBytes = 1024
	if err := a.Loop(context.Background(), LoopRequest{Once: true}); err != nil {
		t.Fatal(err)
	}
	body := f.reviews[7][0].Body
	if !strings.Contains(body, "## Conclave review") || len(body) > 1024 {
		t.Errorf("%d bytes: %q", len(body), body)
	}
}

func TestLoopLogsAPullRequestReviewedByHandOncePerHead(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	f.reviews[7] = []domain.ForgeReview{{Author: loopUser, State: "changes_requested", Body: "Please fix."}}
	var logs bytes.Buffer
	a.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := context.Background()
	l := newLoop(a, f)
	logged := func(level, reason string) int {
		return strings.Count(logs.String(), "level="+level+` msg="pull request skipped" number=7 reason="`+reason+`"`)
	}
	for range 2 {
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if info, debug := logged("INFO", loopSkipReviewed), logged("DEBUG", loopSkipReviewed); info != 1 || debug != 1 {
		t.Fatalf("on the same head: %d at Info, %d at Debug, want 1 and 1", info, debug)
	}
	advanceHead(t, a, dir)
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if info, debug := logged("INFO", loopSkipReviewed), logged("DEBUG", loopSkipReviewed); info != 2 || debug != 1 {
		t.Errorf("after a new head: %d at Info, %d at Debug, want 2 and 1", info, debug)
	}
	// The other skips stay at Debug.
	if strings.Contains(logs.String(), `level=INFO msg="pull request skipped" number=9`) || !strings.Contains(logs.String(), `level=DEBUG msg="pull request skipped" number=9`) {
		t.Errorf("the skip of a pull request opened by the user is not at Debug:\n%s", logs.String())
	}
	if runs(t, a) != 0 {
		t.Errorf("a pull request reviewed by hand was reviewed")
	}
}

func TestLoopTakesUpAnIncludedPullRequestReviewedByHand(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	hand := domain.ForgeReview{Author: loopUser, State: "changes_requested", Body: "Please fix."}
	f.reviews[7] = []domain.ForgeReview{hand}
	var logs bytes.Buffer
	a.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx := context.Background()
	l := newLoop(a, f)
	for _, n := range []int64{7, 9, 42} {
		l.include[n] = true
	}
	for range 2 {
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.reviews[7]) != 2 {
		t.Fatalf("an included pull request was not reviewed once: %+v", f.reviews[7])
	}
	if m, ok := parseLoopMark(f.reviews[7][1].Body); !ok || m.Round != 1 {
		t.Errorf("mark: %+v", m)
	}
	if len(f.reviews[8]) != 1 {
		t.Errorf("a pull request not included was reviewed")
	}
	unheeded := func(number int64, reason string) int {
		return strings.Count(logs.String(), fmt.Sprintf(`level=WARN msg="included pull request not taken up" number=%d reason="%s"`, number, reason))
	}
	if n := unheeded(42, "not open"); n != 1 {
		t.Errorf("an included pull request not open reported %d times, want 1", n)
	}
	if n := unheeded(9, "opened by the authenticated user"); n != 1 {
		t.Errorf("an included pull request opened by the user reported %d times, want 1", n)
	}
	if strings.Contains(logs.String(), "number=7 reason=") {
		t.Errorf("an included pull request taken up is reported:\n%s", logs.String())
	}
	// Once taken up, the flag is spent: a mark the forge loses does not
	// start the rounds over.
	f.reviews[7] = []domain.ForgeReview{hand}
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if runs(t, a) != 1 {
		t.Errorf("the rounds started over: %d runs", runs(t, a))
	}
}

func TestLoopIncludeFromTheRequest(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	f.reviews[7] = []domain.ForgeReview{{Author: loopUser, State: "changes_requested", Body: "Please fix."}}
	if err := a.Loop(context.Background(), LoopRequest{Once: true, Include: []int64{7}}); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 2 {
		t.Errorf("--include did not take the pull request up: %+v", f.reviews[7])
	}
}

func TestLoopKeepsTheIncludeUntilTheReviewIsSubmitted(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	f.reviews[7] = []domain.ForgeReview{{Author: loopUser, State: "changes_requested", Body: "Please fix."}}
	f.submitErrs = loopMaxFailures
	ctx := context.Background()
	l := newLoop(a, f)
	l.include[7] = true
	// The review is refused until given up, then the head moves.
	for range 2 {
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !l.include[7] {
		t.Fatal("the include was spent on a review the forge refused")
	}
	advanceHead(t, a, dir)
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews[7]) != 2 || l.include[7] {
		t.Errorf("the new head was not taken up, or the include not spent: %+v", f.reviews[7])
	}
}

func TestLoopIncludedPullRequestAlreadyFollowedIsReported(t *testing.T) {
	a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	mark := loopMark{Round: 1, Head: f.pr.Head.SHA, Run: "run", Verdict: domain.VerdictRequestChanges}
	f.reviews[7] = []domain.ForgeReview{{Author: loopUser, Body: "Fix it.\n\n" + mark.String()}}
	var logs bytes.Buffer
	a.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	l := newLoop(a, f)
	l.include[7] = true
	// A draft first: the include is not spent, and the reason is reported.
	f.pr.State = "draft"
	if err := l.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.pr.State = "open"
	for range 2 {
		if err := l.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logs.String(), `level=WARN msg="included pull request not taken up" number=7 reason=draft`); n != 1 {
		t.Errorf("an included draft reported %d times, want 1:\n%s", n, logs.String())
	}
	if n := strings.Count(logs.String(), `level=WARN msg="included pull request not taken up" number=7 reason="no change since the last round"`); n != 1 {
		t.Errorf("an included pull request already followed reported %d times, want 1:\n%s", n, logs.String())
	}
	if l.include[7] || runs(t, a) != 0 {
		t.Errorf("include=%v, %d runs", l.include[7], runs(t, a))
	}
}

func TestLoopRequestsChangesFromTheConfiguredSeverity(t *testing.T) {
	for _, c := range []struct {
		from string
		want domain.Verdict
	}{
		{from: "", want: domain.VerdictRequestChanges},
		{from: "low", want: domain.VerdictRequestChanges},
		{from: "medium", want: domain.VerdictComment},
	} {
		t.Run(c.from, func(t *testing.T) {
			a, f, _ := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "lead-low"))
			// Empty, the default applies.
			if c.from != "" {
				a.Config.Loop.RequestChangesFrom = c.from
			}
			if err := a.Loop(context.Background(), LoopRequest{Once: true}); err != nil {
				t.Fatal(err)
			}
			rv := f.reviews[7][0]
			m, _ := parseLoopMark(rv.Body)
			if rv.State != string(c.want) || m.Verdict != c.want || !strings.Contains(rv.Body, "Verdict "+string(c.want)) {
				t.Errorf("state %s, mark %s, body %q, want %s", rv.State, m.Verdict, rv.Body, c.want)
			}
		})
	}
}

func TestLoopLogsADraftOncePerHead(t *testing.T) {
	a, f, dir := newLoopApp(t, agentCfg(t, "r1", config.RoleReviewer, "valid"), agentCfg(t, "lead", config.RoleLead, "valid"))
	f.pr.State = "draft"
	var logs bytes.Buffer
	a.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := context.Background()
	l := newLoop(a, f)
	logged := func(level string) int {
		return strings.Count(logs.String(), "level="+level+` msg="pull request skipped" number=7 reason=`+loopSkipDraft)
	}
	for range 2 {
		if err := l.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if info, debug := logged("INFO"), logged("DEBUG"); info != 1 || debug != 1 {
		t.Fatalf("on the same head: %d at Info, %d at Debug, want 1 and 1", info, debug)
	}
	advanceHead(t, a, dir)
	f.pr.State = "draft"
	if err := l.pass(ctx); err != nil {
		t.Fatal(err)
	}
	if info := logged("INFO"); info != 2 {
		t.Errorf("after a new head: %d at Info, want 2", info)
	}
	if runs(t, a) != 0 {
		t.Errorf("a draft was reviewed")
	}
}
