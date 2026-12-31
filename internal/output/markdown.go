// Package output renders the consolidated review.
package output

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/bornholm/conclave/internal/domain"
)

// Options tune the rendering.
type Options struct {
	ShowAttribution  bool
	ShowFailedAgents bool
}

// JSON writes the review as indented JSON.
func JSON(w io.Writer, review *domain.ConsolidatedReview) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(review)
}

var verdictLabels = map[domain.Verdict]string{
	domain.VerdictApprove:        "Approved",
	domain.VerdictComment:        "Comments",
	domain.VerdictRequestChanges: "Changes requested",
}

var severityHeadings = map[domain.Severity]string{
	domain.SeverityCritical: "Critical findings",
	domain.SeverityHigh:     "High severity findings",
	domain.SeverityMedium:   "Medium severity findings",
	domain.SeverityLow:      "Low severity findings",
	domain.SeverityInfo:     "Informational",
}

// Markdown writes the review as a Markdown document.
func Markdown(w io.Writer, review *domain.ConsolidatedReview, opts Options) error {
	var b strings.Builder
	m := review.Meta
	b.WriteString("## Conclave review\n\n")
	fmt.Fprintf(&b, "**Verdict:** %s  \n", label(review.Verdict))
	if m.Incomplete() {
		fmt.Fprintf(&b, "**Incomplete review:** only %d of %d reviewers reported, it cannot approve  \n", m.ReviewersSucceeded, m.ReviewersTotal)
	}
	if m.PRNumber != 0 {
		fmt.Fprintf(&b, "**Pull request:** #%d — %s  \n", m.PRNumber, escape(m.PRTitle))
	}
	if m.Branch != "" {
		fmt.Fprintf(&b, "**Local commits:** `%s` — %s  \n", m.Branch, escape(m.PRTitle))
	}
	if m.HeadSHA != "" {
		fmt.Fprintf(&b, "**Revision:** `%s`  \n", short(m.HeadSHA))
	}
	if m.ReviewersTotal > 0 {
		fmt.Fprintf(&b, "**Reviewers:** %d/%d successful", m.ReviewersSucceeded, m.ReviewersTotal)
		if !m.LeadUsed {
			b.WriteString(" (lead unavailable, deterministic consolidation)")
		}
		b.WriteString("  \n")
	}
	if len(m.Models) > 0 {
		ids := make([]string, 0, len(m.Models))
		for id := range m.Models {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		parts := make([]string, 0, len(ids))
		for _, id := range ids {
			parts = append(parts, fmt.Sprintf("%s (%s)", id, m.Models[id]))
		}
		fmt.Fprintf(&b, "**Models:** %s  \n", strings.Join(parts, ", "))
	}
	if ci := review.CI; ci != nil {
		fmt.Fprintf(&b, "**CI:** %s  \n", ciLabel(ci))
	}
	if s := strings.TrimSpace(review.Summary); s != "" {
		b.WriteString("\n" + s + "\n")
	}
	writeCI(&b, review.CI)
	if m.Since != nil {
		writeSince(&b, review, opts)
	}

	claims := map[string][]domain.PreviousClaim{}
	for _, p := range review.PreviousFindings {
		claims[p.ID] = p.Claims
	}

	var current domain.Severity = "none"
	inScope, outOfScope := 0, 0
	for _, f := range review.Findings {
		if f.OutOfScope {
			outOfScope++
			continue
		}
		inScope++
		if f.Severity != current {
			current = f.Severity
			h := severityHeadings[current]
			if h == "" {
				h = "Other findings"
			}
			fmt.Fprintf(&b, "\n### %s\n", h)
		}
		fmt.Fprintf(&b, "\n#### %s\n\n", escape(f.Title))
		loc := f.File
		if f.StartLine > 0 {
			loc = fmt.Sprintf("%s:%d", f.File, f.StartLine)
			if f.EndLine > f.StartLine {
				loc += fmt.Sprintf("-%d", f.EndLine)
			}
		}
		if f.PreviousID != "" {
			fmt.Fprintf(&b, "**Still present** from the previous review (%s)  \n", f.PreviousID)
			// A status overruled is shown with the finding it was given.
			if cs := claims[f.PreviousID]; len(cs) > 0 {
				parts := make([]string, len(cs))
				for i, c := range cs {
					parts[i] = claimText(c, opts)
				}
				fmt.Fprintf(&b, "**Also said:** %s  \n", strings.Join(parts, "; "))
			}
		}
		fmt.Fprintf(&b, "**Location:** `%s`  \n", loc)
		fmt.Fprintf(&b, "**Category:** %s  \n", f.Category)
		fmt.Fprintf(&b, "**Confidence:** %d%%  \n", int(f.Confidence*100+0.5))
		if opts.ShowAttribution && len(f.ReportedBy) > 0 {
			fmt.Fprintf(&b, "**Reported by:** %s  \n", strings.Join(f.ReportedBy, ", "))
		}
		if d := strings.TrimSpace(f.Description); d != "" {
			b.WriteString("\n" + d + "\n")
		}
		if e := strings.TrimSpace(f.Evidence); e != "" {
			b.WriteString("\n**Evidence:** " + e + "\n")
		}
		if s := strings.TrimSpace(f.Suggestion); s != "" {
			b.WriteString("\n**Suggestion:** " + s + "\n")
		}
	}

	if inScope == 0 {
		b.WriteString("\n_No findings in the pull request scope._\n")
	}
	if outOfScope > 0 {
		b.WriteString("\n### Out of scope\n\nPre-existing issues in files this pull request does not change. They do not affect the verdict.\n")
		for _, f := range review.Findings {
			if !f.OutOfScope {
				continue
			}
			loc := f.File
			if f.StartLine > 0 {
				loc = fmt.Sprintf("%s:%d", f.File, f.StartLine)
			}
			fmt.Fprintf(&b, "\n- **%s** (`%s`, %s, %s", escape(f.Title), loc, f.Severity, f.Category)
			if opts.ShowAttribution && len(f.ReportedBy) > 0 {
				fmt.Fprintf(&b, ", reported by %s", strings.Join(f.ReportedBy, ", "))
			}
			b.WriteString(")")
			if f.PreviousID != "" {
				fmt.Fprintf(&b, ", still present from the previous review (%s)", f.PreviousID)
			}
			if d := strings.TrimSpace(f.Description); d != "" {
				b.WriteString(" — " + escape(d))
			}
			b.WriteString("\n")
			if f.PreviousID != "" {
				writeClaims(&b, claims[f.PreviousID], opts)
			}
		}
	}

	if len(review.Questions) > 0 {
		b.WriteString("\n### Questions for the author\n\n")
		for _, q := range review.Questions {
			if q.File != "" {
				if q.Line > 0 {
					fmt.Fprintf(&b, "- `%s:%d`: %s\n", q.File, q.Line, strings.TrimSpace(q.Question))
				} else {
					fmt.Fprintf(&b, "- `%s`: %s\n", q.File, strings.TrimSpace(q.Question))
				}
			} else {
				fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(q.Question))
			}
		}
	}

	if opts.ShowFailedAgents && len(review.FailedReviewers) > 0 {
		b.WriteString("\n### Reviewer failures\n\n")
		for _, f := range review.FailedReviewers {
			fmt.Fprintf(&b, "- `%s`: %s\n", f.ID, f.Reason)
		}
	}
	if len(review.Warnings) > 0 {
		b.WriteString("\n### Warnings\n\n")
		for _, w := range review.Warnings {
			fmt.Fprintf(&b, "- %s\n", w)
		}
	}
	if m.RunID != "" {
		fmt.Fprintf(&b, "\n---\n_Run `%s`_\n", m.RunID)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func label(v domain.Verdict) string {
	if l, ok := verdictLabels[v]; ok {
		return l
	}
	return string(v)
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func escape(s string) string {
	return strings.NewReplacer("\n", " ", "\r", "").Replace(strings.TrimSpace(s))
}

// writeSince renders what became of the previous review's findings: the
// fixed and withdrawn ones with their evidence, since they leave the review,
// and those nobody checked. The still-present ones are findings below.
func writeSince(b *strings.Builder, review *domain.ConsolidatedReview, opts Options) {
	prev := review.Meta.Since
	byID := map[string]domain.PreviousStatus{}
	for _, p := range review.PreviousFindings {
		byID[p.ID] = p
	}
	groups := map[domain.PreviousStatusKind][]int{}
	var unchecked []int
	for i := range prev.Findings {
		p, ok := byID[domain.PreviousID(i)]
		if !ok {
			unchecked = append(unchecked, i)
			continue
		}
		groups[p.Status] = append(groups[p.Status], i)
	}
	b.WriteString("\n### Since the previous review\n\n")
	against := fmt.Sprintf("revision `%s`", short(prev.HeadSHA))
	if prev.RunID != "" {
		against = fmt.Sprintf("run `%s`, %s", prev.RunID, against)
	}
	fmt.Fprintf(b, "Measured against %s: %d fixed, %d withdrawn, %d still present, %d not checked.\n",
		against, len(groups[domain.PreviousFixed]), len(groups[domain.PreviousWithdrawn]),
		len(groups[domain.PreviousStillPresent]), len(unchecked))
	for _, sec := range []struct {
		kind  domain.PreviousStatusKind
		title string
	}{{domain.PreviousFixed, "Fixed"}, {domain.PreviousWithdrawn, "Withdrawn"}} {
		if len(groups[sec.kind]) == 0 {
			continue
		}
		fmt.Fprintf(b, "\n**%s**\n\n", sec.title)
		for _, i := range groups[sec.kind] {
			p := byID[domain.PreviousID(i)]
			writePrevious(b, p.ID, prev.Findings[i])
			if e := strings.TrimSpace(p.Evidence); e != "" {
				b.WriteString(": " + escape(e))
			}
			if opts.ShowAttribution && len(p.ReportedBy) > 0 {
				fmt.Fprintf(b, " (%s)", strings.Join(p.ReportedBy, ", "))
			}
			b.WriteString("\n")
			writeClaims(b, p.Claims, opts)
		}
	}
	if len(unchecked) > 0 {
		b.WriteString("\n**Not checked**\n\n")
		for _, i := range unchecked {
			writePrevious(b, domain.PreviousID(i), prev.Findings[i])
			fmt.Fprintf(b, ", %s\n", prev.Findings[i].Severity)
		}
	}
}

// writeClaims renders, under a previous finding, the statuses its reviewers
// gave it that the one kept does not show.
func writeClaims(b *strings.Builder, claims []domain.PreviousClaim, opts Options) {
	for _, c := range claims {
		b.WriteString("  - also said " + claimText(c, opts) + "\n")
	}
}

func claimText(c domain.PreviousClaim, opts Options) string {
	s := string(c.Status)
	if e := strings.TrimSpace(c.Evidence); e != "" {
		s += ": " + escape(e)
	}
	if opts.ShowAttribution && len(c.ReportedBy) > 0 {
		s += fmt.Sprintf(" (%s)", strings.Join(c.ReportedBy, ", "))
	}
	return s
}

func writePrevious(b *strings.Builder, id string, f domain.ConsolidatedFinding) {
	loc := f.File
	if f.StartLine > 0 {
		loc = fmt.Sprintf("%s:%d", f.File, f.StartLine)
	}
	fmt.Fprintf(b, "- %s **%s** (`%s`)", id, escape(f.Title), loc)
}

// ciLabel says in a few words how the CI of the head went.
func ciLabel(ci *domain.CIStatus) string {
	if ci.Error != "" {
		return "unknown, the checks could not be read"
	}
	blocking := 0
	for _, c := range ci.Checks {
		if c.Blocking {
			blocking++
		}
	}
	switch ci.State() {
	case domain.CheckFailure:
		return fmt.Sprintf("failed (%d of %d checks)", len(ci.Blocking(domain.CheckFailure)), blocking)
	case domain.CheckPending:
		return fmt.Sprintf("still running (%d of %d checks)", len(ci.Blocking(domain.CheckPending)), blocking)
	}
	if blocking == 0 {
		return "no check"
	}
	return fmt.Sprintf("passed (%d checks)", blocking)
}

// writeCI lists the checks that keep the pull request from being approved.
func writeCI(b *strings.Builder, ci *domain.CIStatus) {
	failed, pending := ci.Blocking(domain.CheckFailure), ci.Blocking(domain.CheckPending)
	if len(failed)+len(pending) == 0 {
		return
	}
	b.WriteString("\n### CI\n\n")
	for _, c := range failed {
		fmt.Fprintf(b, "- `%s` failed", c.Name)
		if c.Conclusion != "" && c.Conclusion != string(c.State) {
			fmt.Fprintf(b, " (%s)", c.Conclusion)
		}
		if c.URL != "" {
			fmt.Fprintf(b, ": <%s>", strings.NewReplacer("<", "%3C", ">", "%3E", " ", "%20").Replace(escape(c.URL)))
		}
		b.WriteString("\n")
		for _, a := range c.Annotations {
			loc := a.Path
			if a.StartLine > 0 {
				loc = fmt.Sprintf("%s:%d", a.Path, a.StartLine)
			}
			fmt.Fprintf(b, "  - `%s`: %s\n", loc, escape(firstLine(a.Message)))
		}
	}
	for _, c := range pending {
		fmt.Fprintf(b, "- `%s` has not finished\n", c.Name)
	}
}

// firstLine is the first line of s, for a message quoted in a list.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i]) + " …"
	}
	return s
}
