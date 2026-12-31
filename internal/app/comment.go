package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bornholm/conclave/internal/agent"
	"github.com/bornholm/conclave/internal/artifact"
	"github.com/bornholm/conclave/internal/config"
	"github.com/bornholm/conclave/internal/domain"
	"github.com/bornholm/conclave/internal/output"
	"github.com/bornholm/conclave/internal/prompt"
)

// CommentRequest asks for the comment that publishes a review.
type CommentRequest struct {
	// Result is the review, and the run whose directory keeps the comment.
	Result *ReviewResult
	// PR is the pull request reviewed: its title and description set the
	// language of the comment.
	PR               *domain.PullRequest
	Round, MaxRounds int
	// RequestChangesFrom is the threshold the review's verdict was raised
	// from, if any: the comment keeps every finding at or above it.
	RequestChangesFrom domain.Severity
	// Released says the review is the previous round's, given again with
	// the verdict the CI held back now that it has finished.
	Released bool
	// StartedOver says the rounds start over, for changes requested by hand
	// after an approval.
	StartedOver bool
	// ByHand says the review would have approved, had changes not been
	// requested by hand while it ran.
	ByHand bool
}

// Comment is what a writer made of a review.
type Comment struct {
	Body     string
	Language string
	Warnings []string
}

// WriteComment has the loop's writer turn a review into the comment
// published on the pull request, in the pull request's language. The
// comment is kept in the run directory, next to the review.
func (a *App) WriteComment(ctx context.Context, req CommentRequest) (*Comment, error) {
	cfg := a.Config
	log := a.logger()
	review := req.Result.Review
	if review == nil {
		return nil, errors.New("no review to write a comment for")
	}
	store, err := artifact.Open(filepath.Dir(req.Result.RunDir), filepath.Base(req.Result.RunDir))
	if err != nil {
		return nil, err
	}
	// The writer needs what the author is told, not how the run went.
	var md bytes.Buffer
	if err := output.Markdown(&md, review, output.Options{}); err != nil {
		return nil, err
	}
	wtBase := a.WorktreeBase
	if wtBase == "" {
		wtBase = filepath.Join(os.TempDir(), "conclave")
	}
	if err := os.MkdirAll(wtBase, 0o755); err != nil {
		return nil, fmt.Errorf("create working directory: %w", err)
	}
	dir, err := os.MkdirTemp(wtBase, "comment-")
	if err != nil {
		return nil, fmt.Errorf("create working directory: %w", err)
	}
	defer os.RemoveAll(dir)
	workdir, tmp := filepath.Join(dir, "work"), filepath.Join(dir, "tmp")
	for _, d := range []string{workdir, tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("create working directory: %w", err)
		}
	}

	writer := cfg.LoopWriter()
	p, err := prompt.Comment(prompt.CommentInput{
		AgentID: writer.ID, Worktree: workdir, PR: req.PR, Review: md.String(),
		Verdict: review.Verdict, Round: req.Round, MaxRounds: req.MaxRounds,
		Incremental: review.Meta.Since != nil, Released: req.Released, StartedOver: req.StartedOver, ByHand: req.ByHand, Incomplete: review.Meta.Incomplete(), WithoutCI: noCI(review.CI), MaxBytes: commentBytes(cfg), KeepFrom: keepFrom(req.RequestChangesFrom),
	})
	if err != nil {
		return nil, err
	}
	name := "comment-" + writer.ID
	_ = store.Write("prompts", name+".txt", p)
	log.Info("writer started", "agent", writer.ID, "round", req.Round)
	runner := &agent.Runner{Process: a.process(), TempDir: tmp}
	res := runner.Run(ctx, cfg, writer, workdir, p)
	if res.Result != nil {
		_ = store.Write("raw", name+".stdout", res.Result.Stdout)
		_ = store.Write("raw", name+".stderr", res.Result.Stderr)
	}
	if res.Err != nil {
		return nil, fmt.Errorf("writer %s: %w", writer.ID, res.Err)
	}
	ex := domain.AgentExecution{ID: writer.ID, Role: writer.Role, Worktree: workdir}
	ad, err := a.adapt(&run{store: store}, writer, res.Result.Stdout, &ex)
	if err != nil {
		return nil, fmt.Errorf("writer %s: %w", writer.ID, err)
	}
	// Checked as it is published: a finding the cap took off is gone from
	// what the author reads, whoever is to blame.
	rep, warnings, err := agent.ParseCommentReport(ad.Report, commentBytes(cfg))
	if err != nil {
		return nil, fmt.Errorf("writer %s: invalid comment: %w", writer.ID, err)
	}
	missing := missingFindings(review, rep.Body, keepFrom(req.RequestChangesFrom))
	missingChecks := missingChecks(review, rep.Body)
	warnings = append(ex.Warnings, warnings...)
	// final/comment.md is what the author reads, which the loop writes once
	// it knows: this comment, or the review it falls back to.
	if len(missing) > 0 || len(missingChecks) > 0 {
		_ = store.Write("final", "comment-rejected.md", []byte(rep.Body+"\n"))
		var reasons []string
		if len(missing) > 0 {
			reasons = append(reasons, fmt.Sprintf("the finding(s) at %s, rated %s or above", strings.Join(missing, ", "), keepFrom(req.RequestChangesFrom)))
		}
		if len(missingChecks) > 0 {
			reasons = append(reasons, "the failed CI check(s) "+strings.Join(missingChecks, ", "))
		}
		return nil, fmt.Errorf("writer %s: the comment leaves out %s", writer.ID, strings.Join(reasons, ", and "))
	}
	_ = store.WriteJSON("final", "comment.json", rep)
	log.Info("writer finished", "agent", writer.ID, "language", rep.Language, "bytes", len(rep.Body), "duration", res.Duration.Round(time.Millisecond))
	return &Comment{Body: rep.Body, Language: rep.Language, Warnings: warnings}, nil
}

// loopMarkRoom is the room kept for the loop's mark under
// loop.max_comment_bytes: a run id, a commit id, a verdict and a round fit
// in well under it.
const loopMarkRoom = 256

// commentBytes is the size of the comment proper: the comment is checked at
// that size, and what the forge receives, the mark included, stays under
// loop.max_comment_bytes.
func commentBytes(cfg *config.Config) int { return cfg.Loop.MaxCommentBytes - loopMarkRoom }

// keepFrom is the lowest severity of a finding the comment must keep:
// medium, or the threshold the verdict was raised from when it is lower,
// since a finding that requests changes is one the author has to be told
// about.
func keepFrom(from domain.Severity) domain.Severity {
	if from.Valid() && from.Rank() > domain.SeverityMedium.Rank() && from != domain.SeverityInfo {
		return from
	}
	return domain.SeverityMedium
}

// missingFindings returns the files of the findings rated from or above,
// out-of-scope ones aside, that a comment does not name. The writer is told to keep them all, and a
// comment published under the user's account that silently drops one says
// less than the decision it comes with. The file path is the one part of a
// finding no translation changes.
func missingFindings(review *domain.ConsolidatedReview, body string, from domain.Severity) []string {
	var missing []string
	for _, f := range review.Findings {
		if f.Severity.Rank() > from.Rank() || f.OutOfScope || f.File == "" || strings.Contains(body, f.File) || slices.Contains(missing, f.File) {
			continue
		}
		missing = append(missing, f.File)
	}
	return missing
}

// missingChecks returns the names of the failed blocking checks a comment
// does not name in backticks, as the review writes them: they request
// changes as a finding does, and the author has to know which job to look
// at. A bare name would be found in any sentence when it is "test".
func missingChecks(review *domain.ConsolidatedReview, body string) []string {
	var missing []string
	for _, c := range review.CI.Blocking(domain.CheckFailure) {
		if !strings.Contains(body, "`"+c.Name+"`") && !slices.Contains(missing, c.Name) {
			missing = append(missing, c.Name)
		}
	}
	return missing
}
