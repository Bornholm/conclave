package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/conclave/internal/domain"
)

// Limits bound the accepted report.
type Limits struct {
	MaxFindings   int
	MaxFieldBytes int
	// Previous is the number of findings of the previous review, in an
	// incremental review: ids P1 to P<Previous> are valid. Zero means the
	// review is not incremental.
	Previous int
}

// DefaultLimits are used when none are given.
var DefaultLimits = Limits{MaxFindings: 200, MaxFieldBytes: 16 << 10}

// DecodeElements decodes each element of a report's array on its own: one
// whose field has the wrong type, such as a confidence written as the
// severity, is dropped with a warning instead of failing the whole report,
// which would lose every other finding with it.
func DecodeElements[T any](raws []json.RawMessage, what string) ([]T, []string) {
	var out []T
	var warnings []string
	for i, raw := range raws {
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			// The title tells it apart: the checks that follow number the
			// elements that did decode. It is the agent's text, so it is cut.
			var named struct {
				Title string `json:"title"`
			}
			_ = json.Unmarshal(raw, &named)
			warnings = append(warnings, fmt.Sprintf("%s %d (%q) rejected: %v", what, i, truncate(named.Title, 80), err))
			continue
		}
		out = append(out, v)
	}
	return out, warnings
}

// FileChecker reports whether a path exists in the reviewed tree.
type FileChecker func(path string) bool

// missingVerdictWarning explains the verdict of a report that gave none.
const missingVerdictWarning = "the report gives no verdict, so the analysis reports it as comment"

// ParseReport decodes and validates a reviewer report. Invalid findings are
// dropped with a warning; structural problems return an error.
//
// A report whose only fault is to give no verdict is kept, as "comment": some
// models write the whole review and leave that one member out, again when they
// are asked for it, and the findings are worth more than the verdict, which the
// lead decides on its own. It never counts as an approval. The summary and the
// findings must be there, so that a stub does not pass for a review of nothing,
// and a verdict that is given but unknown is still an error.
func ParseReport(raw []byte, agentID string, changed map[string]bool, exists FileChecker, lim Limits) (*domain.AgentReport, []string, error) {
	data, err := ExtractJSON(raw, "schema_version")
	if err != nil {
		return nil, nil, err
	}
	var aux struct {
		domain.AgentReport
		Findings         []json.RawMessage `json:"findings"`
		Questions        []json.RawMessage `json:"questions"`
		PreviousFindings []json.RawMessage `json:"previous_findings"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return nil, nil, fmt.Errorf("decode report: %w", err)
	}
	rep := aux.AgentReport
	var dw, w []string
	rep.Findings, dw = DecodeElements[domain.Finding](aux.Findings, "finding")
	rep.Questions, w = DecodeElements[domain.Question](aux.Questions, "question")
	dw = append(dw, w...)
	rep.PreviousFindings, w = DecodeElements[domain.PreviousStatus](aux.PreviousFindings, "previous finding")
	dw = append(dw, w...)
	if rep.SchemaVersion != domain.ReportSchemaVersion {
		return nil, nil, fmt.Errorf("unsupported schema_version %q", rep.SchemaVersion)
	}
	if rep.Reviewer.ID != agentID {
		return nil, nil, fmt.Errorf("reviewer id %q does not match agent %q", rep.Reviewer.ID, agentID)
	}
	if rep.Verdict == "" && aux.Findings != nil && strings.TrimSpace(rep.Summary) != "" {
		rep.Verdict = domain.VerdictComment
		dw = append(dw, missingVerdictWarning)
	}
	if !rep.Verdict.Valid() {
		return nil, nil, fmt.Errorf("invalid verdict %q", rep.Verdict)
	}
	if lim.MaxFindings <= 0 {
		previous := lim.Previous
		lim = DefaultLimits
		lim.Previous = previous
	}
	rep.Summary = truncate(rep.Summary, lim.MaxFieldBytes)
	warnings := dw
	kept := rep.Findings[:0]
	for i, f := range rep.Findings {
		if len(kept) >= lim.MaxFindings {
			warnings = append(warnings, fmt.Sprintf("dropped findings beyond the limit of %d", lim.MaxFindings))
			break
		}
		f, err := normalizeFinding(f, changed, exists, lim)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("finding %d (%q) rejected: %v", i, truncate(f.Title, 60), err))
			continue
		}
		if f.ID == "" {
			f.ID = fmt.Sprintf("%s-%d", agentID, i+1)
		}
		if f.PreviousID, err = NormalizePreviousID(f.PreviousID, lim.Previous); err != nil {
			warnings = append(warnings, fmt.Sprintf("finding %d (%q): %v, link dropped", i, truncate(f.Title, 60), err))
		}
		kept = append(kept, f)
	}
	rep.Findings = kept
	var pw []string
	rep.PreviousFindings, pw = NormalizePrevious(rep.PreviousFindings, lim.Previous, lim.MaxFieldBytes)
	warnings = append(warnings, pw...)
	// A reviewer speaks for itself only.
	for i := range rep.PreviousFindings {
		rep.PreviousFindings[i].ReportedBy = nil
	}
	qs := rep.Questions[:0]
	for _, q := range rep.Questions {
		if strings.TrimSpace(q.Question) == "" {
			continue
		}
		q.Question = truncate(q.Question, lim.MaxFieldBytes)
		if q.File != "" {
			if p, err := cleanPath(q.File); err == nil {
				q.File = p
			} else {
				q.File = ""
			}
		}
		qs = append(qs, q)
	}
	rep.Questions = qs
	return &rep, warnings, nil
}

func normalizeFinding(f domain.Finding, changed map[string]bool, exists FileChecker, lim Limits) (domain.Finding, error) {
	f.Severity = domain.Severity(strings.ToLower(strings.TrimSpace(string(f.Severity))))
	if !f.Severity.Valid() {
		return f, fmt.Errorf("unknown severity %q", f.Severity)
	}
	f.Category = domain.NormalizeCategory(string(f.Category))
	if f.Confidence < 0 || f.Confidence > 1 {
		return f, fmt.Errorf("confidence %v out of [0,1]", f.Confidence)
	}
	p, err := cleanPath(f.File)
	if err != nil {
		return f, err
	}
	f.File = p
	// A finding about the file as a whole (a missing translation, an outdated
	// page) has no line to point at: it is anchored on the first one rather
	// than dropped.
	if f.StartLine < 1 {
		f.StartLine = 1
	}
	if f.EndLine < f.StartLine {
		f.EndLine = f.StartLine
	}
	if strings.TrimSpace(f.Title) == "" {
		return f, errors.New("empty title")
	}
	if exists != nil && !exists(f.File) {
		return f, fmt.Errorf("file %q does not exist at head", f.File)
	}
	// A finding outside the pull request is kept but flagged: it may be a
	// pre-existing problem worth knowing about, yet it must not drive the verdict.
	f.OutOfScope = len(changed) > 0 && !changed[f.File]
	f.Title = truncate(f.Title, 512)
	f.Description = truncate(f.Description, lim.MaxFieldBytes)
	f.Evidence = truncate(f.Evidence, lim.MaxFieldBytes)
	f.Suggestion = truncate(f.Suggestion, lim.MaxFieldBytes)
	return f, nil
}

// cleanPath validates a repository-relative path.
func cleanPath(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(p, "./")
	if p == "" {
		return "", errors.New("empty file path")
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, ":") && strings.Index(p, ":") < strings.Index(p, "/") && strings.Index(p, ":") == 1 {
		return "", fmt.Errorf("absolute path %q", p)
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") || strings.HasPrefix(c, "/") {
		return "", fmt.Errorf("path %q escapes the repository", p)
	}
	return c, nil
}

func truncate(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return CutRunes(s, max) + "…"
}

// CutRunes cuts s to at most max bytes without leaving a partial rune at the
// end. Cutting mid-rune leaves invalid UTF-8 in the prompts and in the
// artifacts, where the JSON encoder silently turns it into U+FFFD.
//
// It backs off by at most three bytes, the longest a trailing partial rune
// can be. That bound is the whole point: walking back until the prefix is
// valid would delete everything between an earlier bad byte and the cut,
// which is far worse than the broken rune it repairs. A byte that is invalid
// for some other reason is left where it is, as it was before any cutting.
func CutRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := s[:max]
	for i := 0; i < utf8.UTFMax && len(cut) > 0; i++ {
		// A complete rune at the end, valid or not, stops the back-off.
		// Only the byte-by-byte remains of one that the cut split are
		// dropped, and RuneError with a width of one byte is exactly that.
		if r, size := utf8.DecodeLastRuneInString(cut); r != utf8.RuneError || size > 1 {
			break
		}
		cut = cut[:len(cut)-1]
	}
	return cut
}

// ChangedSet builds the lookup of files touched by the pull request.
func ChangedSet(files []domain.ChangedFile) map[string]bool {
	m := make(map[string]bool, len(files))
	for _, f := range files {
		m[path.Clean(f.Path)] = true
	}
	return m
}

// SortedKeys returns the map keys in order, for deterministic output.
func SortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// NormalizeFindingFields validates and normalizes the common finding fields
// without checking membership in the changed file set.
func NormalizeFindingFields(f domain.Finding, exists FileChecker) (domain.Finding, error) {
	return normalizeFinding(f, nil, exists, DefaultLimits)
}

// NormalizePreviousID validates a link to a previous finding: "" stays "", and
// an id outside P1 to P<n> is an error, the link being dropped.
func NormalizePreviousID(id string, n int) (string, error) {
	id = strings.ToUpper(strings.TrimSpace(id))
	if id == "" {
		return "", nil
	}
	if !validPreviousID(id, n) {
		if n == 0 {
			return "", fmt.Errorf("previous_id %q in a review that is not incremental", id)
		}
		return "", fmt.Errorf("previous_id %q is not one of P1 to P%d", id, n)
	}
	return id, nil
}

func validPreviousID(id string, n int) bool {
	i, ok := domain.PreviousIndex(id)
	return ok && i < n
}

// NormalizePrevious validates the statuses given to the previous findings.
// An entry with an unknown id or status is dropped, and so is a "fixed" or
// "withdrawn" without evidence: either one takes a finding off the review,
// and a wrong one buries a real problem. The first entry for an id wins.
func NormalizePrevious(in []domain.PreviousStatus, n, maxFieldBytes int) ([]domain.PreviousStatus, []string) {
	if len(in) == 0 {
		return nil, nil
	}
	if n == 0 {
		return nil, []string{"previous_findings given, but there is no previous finding to give a status to, ignored"}
	}
	if maxFieldBytes <= 0 {
		maxFieldBytes = DefaultLimits.MaxFieldBytes
	}
	var out []domain.PreviousStatus
	var warnings []string
	seen := map[string]bool{}
	for _, p := range in {
		p.ID = strings.ToUpper(strings.TrimSpace(p.ID))
		p.Status = domain.PreviousStatusKind(strings.ToLower(strings.TrimSpace(string(p.Status))))
		p.Evidence = truncate(strings.TrimSpace(p.Evidence), maxFieldBytes)
		// Conclave fills the claims from the reviewers' own reports.
		if len(p.Claims) > 0 {
			warnings = append(warnings, fmt.Sprintf("previous finding %s: claims are filled by Conclave, those given ignored", p.ID))
			p.Claims = nil
		}
		switch {
		case !validPreviousID(p.ID, n):
			warnings = append(warnings, fmt.Sprintf("previous finding %q is not one of P1 to P%d, ignored", p.ID, n))
		case !p.Status.Valid():
			warnings = append(warnings, fmt.Sprintf("previous finding %s: unknown status %q, ignored", p.ID, p.Status))
		case p.Status != domain.PreviousStillPresent && p.Evidence == "":
			warnings = append(warnings, fmt.Sprintf("previous finding %s: %s without evidence, ignored", p.ID, p.Status))
		case seen[p.ID]:
			warnings = append(warnings, fmt.Sprintf("previous finding %s given twice, the first status kept", p.ID))
		default:
			seen[p.ID] = true
			out = append(out, p)
		}
	}
	return out, warnings
}
