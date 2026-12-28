// Package config loads and validates the .conclave.yaml configuration file.
package config

import "time"

const (
	// CurrentVersion is the only supported configuration schema version.
	CurrentVersion = 1

	ProviderGitHub  = "github"
	ProviderGitea   = "gitea"
	ProviderGitLab  = "gitlab"
	ProviderRedmine = "redmine"

	RoleReviewer = "reviewer"
	RoleLead     = "lead"

	InputStdin    = "stdin"
	InputArgument = "argument"
	InputFile     = "file"

	FormatMarkdown = "markdown"
	FormatJSON     = "json"

	OutputAuto   = "auto"
	OutputPiJSON = "pi-json"

	// PromptFilePlaceholder is substituted in agent commands when input is "file".
	PromptFilePlaceholder = "{prompt_file}"
	// WorktreePlaceholder is substituted in agent commands with the absolute
	// worktree path, for tools that take an explicit directory flag.
	WorktreePlaceholder = "{worktree}"

	DefaultFileName = ".conclave.yaml"
)

// Config is the root configuration document.
type Config struct {
	Version int `yaml:"version"`
	// Inherits false stops the search for the configurations this one
	// inherits: the .conclave.yaml files of the directories above it are not
	// read. Nil means true.
	Inherits *bool `yaml:"inherits"`
	// EnvFile is the file of KEY=VALUE lines loaded into the environment,
	// relative to the working directory. Empty means .env, which is
	// optional: missing, unreadable or not parsing, it is ignored.
	EnvFile string        `yaml:"env_file"`
	Forge   ForgeConfig   `yaml:"forge"`
	Review  ReviewConfig  `yaml:"review"`
	Triage  TriageConfig  `yaml:"triage"`
	Plan    PlanConfig    `yaml:"plan"`
	Ask     AskConfig     `yaml:"ask"`
	Loop    LoopConfig    `yaml:"loop"`
	CI      CIConfig      `yaml:"ci"`
	Output  OutputConfig  `yaml:"output"`
	Agents  []AgentConfig `yaml:"agents"`

	// Vars are the values ${vars.name} stands for in the other fields, and
	// Profiles the fragments of configuration to choose from. Load resolves
	// both: they are empty in the configuration it returns.
	Vars     map[string]string  `yaml:"vars"`
	Profiles map[string]Profile `yaml:"profiles"`
	// Profile names the profile applied when nothing else selects one. In
	// the configuration Load returns, it is the one that was applied.
	Profile string `yaml:"profile"`
	// ProfileNames are the profiles declared, sorted.
	ProfileNames []string `yaml:"-"`

	// Sources are the files this configuration was merged from, the
	// farthest ancestor first and the file loaded last.
	Sources []string `yaml:"-"`
	// Env is what LoadEnv took from the env file.
	Env EnvReport `yaml:"-"`
}

// Label sources.
const (
	LabelSourceForge = "forge"
	LabelSourceList  = "list"
)

// TriageConfig tunes the triage run. It deliberately reuses the review
// timeouts and the same agents: a triage is the same machinery with another
// prompt.
type TriageConfig struct {
	MaxParallel int `yaml:"max_parallel"`
	// Reviewers restricts the triage to these agent ids. Empty means the
	// first configured reviewer, since triaging a ticket rarely needs three
	// opinions the way reviewing a diff does.
	Reviewers []string `yaml:"reviewers"`
	// UseLead runs the lead over the whole batch. Default true.
	UseLead *bool        `yaml:"use_lead"`
	Labels  LabelsConfig `yaml:"labels"`
	Limits  TriageLimits `yaml:"limits"`
	// MinApplyConfidence is the floor under which --apply leaves an issue
	// alone. Writing to the forge is the one thing a triage cannot undo by
	// running again.
	MinApplyConfidence float64 `yaml:"min_apply_confidence"`
	// StatusLabels maps a triage status to a forge label to propose with it.
	StatusLabels map[string]string `yaml:"status_labels"`
}

// PlanConfig tunes a plan run. Like triage it reuses the review timeouts and
// the same agents: a plan is the same machinery with another prompt.
type PlanConfig struct {
	MaxParallel int `yaml:"max_parallel"`
	// Planners restricts the plan to these agent ids. Empty means every
	// reviewer: unlike a triage, where one opinion usually settles it, two
	// designs of the same change are worth comparing.
	Planners []string `yaml:"planners"`
	// UseLead runs the lead over the plans. Default true.
	UseLead *bool      `yaml:"use_lead"`
	Limits  PlanLimits `yaml:"limits"`
}

// AskConfig tunes an ask run. Like triage and plan it reuses the review
// timeouts and the same agents: answering a question is the same machinery
// with another prompt, and without a forge.
type AskConfig struct {
	MaxParallel int `yaml:"max_parallel"`
	// Respondents restricts the question to these agent ids. Empty means
	// every reviewer: a question asked to one agent is a question asked to
	// one agent, and conclave exists to ask several.
	Respondents []string `yaml:"respondents"`
	// UseLead runs the lead over the answers. Default true.
	UseLead *bool     `yaml:"use_lead"`
	Limits  AskLimits `yaml:"limits"`
}

// LoopConfig tunes `conclave loop`, which reviews the pull requests waiting
// for one and follows them round after round.
type LoopConfig struct {
	// Interval is the time between two passes over the open pull requests.
	Interval time.Duration `yaml:"interval"`
	// MaxRounds is how many reviews a pull request gets at most. The last
	// one says no other will follow.
	MaxRounds int `yaml:"max_rounds"`
	// Writer is the agent that turns the review into the comment published,
	// in the pull request's language. Empty means the lead.
	Writer string `yaml:"writer"`
	// MaxCommentBytes caps the review body submitted, the loop's mark
	// included, under the forges' own limit on a review body.
	MaxCommentBytes int `yaml:"max_comment_bytes"`
	// RequestChangesFrom is the lowest severity of an in-scope finding that
	// makes the loop request changes, whatever verdict the lead gave: a
	// comment does not block the merge, and the loop only comes back on a
	// new head.
	RequestChangesFrom string `yaml:"request_changes_from"`
}

// CIConfig says how the CI of a pull request weighs on its review: a failed
// check requests changes, and a check still running keeps the review from
// approving.
type CIConfig struct {
	// Enabled reads the checks of the pull request head. Nil means true.
	Enabled *bool `yaml:"enabled"`
	// Required, when set, restricts the checks that decide the verdict to
	// the ones whose name matches one of these patterns, and waits for each
	// of them to report. Empty means every check reported on the head.
	Required []string `yaml:"required"`
	// Ignore lists the patterns of the check names that never decide the
	// verdict, typically an optional or flaky job. The agents still see
	// them. It wins over Required.
	Ignore []string `yaml:"ignore"`
	// MaxWait is how long `conclave loop` waits for the checks of a head to
	// finish before reviewing it anyway, then without approving. Nil means
	// DefaultCIMaxWait; 0 reviews at once.
	MaxWait *time.Duration `yaml:"max_wait"`
}

// AskLimits bound an ask run.
type AskLimits struct {
	// MaxQuestionBytes caps the question itself.
	MaxQuestionBytes int `yaml:"max_question_bytes"`
	// MaxContextBytes caps the context read from stdin. It is the reason
	// stdin exists: a question may come with a log, a diff or a document.
	MaxContextBytes int `yaml:"max_context_bytes"`
	// MaxAnswerBytes caps one answer, which is a document, not a field.
	MaxAnswerBytes int `yaml:"max_answer_bytes"`
	MaxKeyPoints   int `yaml:"max_key_points"`
	MaxReferences  int `yaml:"max_references"`
}

// PlanLimits bound a plan run.
type PlanLimits struct {
	MaxSteps      int `yaml:"max_steps"`
	MaxComments   int `yaml:"max_comments"`
	MaxReferences int `yaml:"max_references"`
}

// LabelsConfig says where the label taxonomy comes from and which part of it
// is a category an agent may propose.
type LabelsConfig struct {
	Source   string            `yaml:"source"`
	List     []string          `yaml:"list"`
	Include  []string          `yaml:"include"`
	Exclude  []string          `yaml:"exclude"`
	Describe map[string]string `yaml:"describe"`
	// MaxLabels caps how many labels an agent may propose per issue.
	MaxLabels int `yaml:"max_labels"`
}

// TriageLimits bounds a triage run.
type TriageLimits struct {
	MaxIssues     int `yaml:"max_issues"`
	MaxComments   int `yaml:"max_comments"`
	MaxReferences int `yaml:"max_references"`
}

// ForgeConfig describes the forge hosting the pull request.
type ForgeConfig struct {
	Provider string `yaml:"provider"`
	Remote   string `yaml:"remote"`
	BaseURL  string `yaml:"base_url"`
	TokenEnv string `yaml:"token_env"`
}

// ReviewConfig tunes the review run.
type ReviewConfig struct {
	MaxParallel   int           `yaml:"max_parallel"`
	Timeout       time.Duration `yaml:"timeout"`
	AgentTimeout  time.Duration `yaml:"agent_timeout"`
	LeadTimeout   time.Duration `yaml:"lead_timeout"`
	KeepWorktrees bool          `yaml:"keep_worktrees"`
	FailFast      bool          `yaml:"fail_fast"`
	Include       IncludeConfig `yaml:"include"`
	Limits        LimitsConfig  `yaml:"limits"`
	// DiffExclude lists Git pathspec patterns left out of the diff given in
	// the prompt, typically generated files: "*_templ.go", "*.min.css". The
	// agents still have the whole worktree, and the changed-files list still
	// names them. A "*" matches across directories, as in any Git pathspec.
	DiffExclude []string `yaml:"diff_exclude"`
	// ReportRetries is how many times a reviewer that exited normally but
	// returned no usable report is run again, with its own last words and
	// the output contract. Nil means DefaultReportRetries; 0 disables it.
	ReportRetries *int `yaml:"report_retries"`
	// APIRetries is how many times a reviewer whose model could not be
	// reached (a connection timeout, an overloaded provider) is run again
	// from the start, after APIRetryDelay. A refusal (quota, budget) is never
	// retried. Nil means DefaultAPIRetries; 0 disables it.
	APIRetries *int `yaml:"api_retries"`
	// APIRetryDelay is the pause before such a run. Nil means
	// DefaultAPIRetryDelay.
	APIRetryDelay *time.Duration `yaml:"api_retry_delay"`
	// ReportGrace is how much time past its timeout a reviewer that ran out of
	// time gets to turn what it wrote into a report, on a run of its own and
	// with its tools. Nil means DefaultReportGrace; 0 disables it, which is
	// what a run whose agents pace themselves needs.
	ReportGrace *time.Duration `yaml:"report_grace"`
	// Quorum is how many reviewer reports are enough for the lead to start
	// soon: once that many reviewers have reported, the others get
	// StragglerGrace more and are then stopped, keeping what they had
	// written. 0 means every reviewer but one.
	Quorum int `yaml:"quorum"`
	// StragglerGrace is how long the reviewers still running get once the
	// quorum is reached. Nil means DefaultStragglerGrace; 0 waits for every
	// reviewer.
	StragglerGrace *time.Duration `yaml:"straggler_grace"`
	// RunningLabel is put on the pull request while the review runs and
	// taken off when it ends, whether it succeeded, failed or was
	// interrupted. Empty disables it.
	RunningLabel string `yaml:"running_label"`
}

// IncludeConfig selects which context is given to agents.
type IncludeConfig struct {
	AssociatedIssues *bool `yaml:"associated_issues"`
	Discussion       *bool `yaml:"discussion"`
	ChangedFiles     *bool `yaml:"changed_files"`
	Diff             *bool `yaml:"diff"`
}

// LimitsConfig bounds sizes to keep the run safe.
type LimitsConfig struct {
	MaxOutputBytes int64 `yaml:"max_output_bytes"`
	MaxDiffBytes   int64 `yaml:"max_diff_bytes"`
	// MaxInlineDiffBytes is the size up to which the diff is inlined in the
	// reviewer prompt. A larger diff is written to a file in the worktree,
	// which the prompt indexes, so the reviewer reads it in pieces instead
	// of starting with its context window half full. 0 means
	// DefaultMaxInlineDiffBytes.
	MaxInlineDiffBytes int64 `yaml:"max_inline_diff_bytes"`
	MaxFiles           int   `yaml:"max_files"`
	MaxFindings        int   `yaml:"max_findings"`
	MaxIssues          int   `yaml:"max_issues"`
	MaxComments        int   `yaml:"max_comments"`
	MaxCommentBytes    int   `yaml:"max_comment_bytes"`
}

// OutputConfig controls rendering.
type OutputConfig struct {
	Format           string `yaml:"format"`
	ShowAttribution  *bool  `yaml:"show_attribution"`
	ShowFailedAgents *bool  `yaml:"show_failed_agents"`
}

// AgentConfig describes one local agent command.
type AgentConfig struct {
	ID                string            `yaml:"id"`
	Role              string            `yaml:"role"`
	Command           []string          `yaml:"command"`
	Input             string            `yaml:"input"`
	Output            string            `yaml:"output"`
	Model             string            `yaml:"model"`
	MaxOutputBytes    int64             `yaml:"max_output_bytes"`
	Specialties       []string          `yaml:"specialties"`
	Environment       map[string]string `yaml:"environment"`
	InheritEnv        *bool             `yaml:"inherit_env"`
	AllowProtectedEnv bool              `yaml:"allow_protected_env"`
	Timeout           time.Duration     `yaml:"timeout"`
	// Disabled leaves the agent out, typically one a project inherits and
	// must not run: {id: claude, disabled: true}.
	Disabled bool `yaml:"disabled"`
}

// Inherited returns the files this configuration inherited, the farthest
// first, without the file loaded itself.
func (c *Config) Inherited() []string {
	if len(c.Sources) == 0 {
		return nil
	}
	return c.Sources[:len(c.Sources)-1]
}

// TriageReviewers returns the agents a triage run uses: the ones named in
// triage.reviewers, or the first configured reviewer.
func (c *Config) TriageReviewers() []AgentConfig {
	all := c.Reviewers()
	if len(c.Triage.Reviewers) == 0 {
		if len(all) == 0 {
			return nil
		}
		return all[:1]
	}
	byID := make(map[string]AgentConfig, len(all))
	for _, a := range all {
		byID[a.ID] = a
	}
	var out []AgentConfig
	for _, id := range c.Triage.Reviewers {
		if a, ok := byID[id]; ok {
			out = append(out, a)
		}
	}
	return out
}

// Planners returns the agents a plan run uses: the ones named in
// plan.planners, or every configured reviewer.
func (c *Config) Planners() []AgentConfig {
	all := c.Reviewers()
	if len(c.Plan.Planners) == 0 {
		return all
	}
	byID := make(map[string]AgentConfig, len(all))
	for _, a := range all {
		byID[a.ID] = a
	}
	var out []AgentConfig
	for _, id := range c.Plan.Planners {
		if a, ok := byID[id]; ok {
			out = append(out, a)
		}
	}
	return out
}

// Respondents returns the agents an ask run uses: the ones named in
// ask.respondents, or every configured reviewer.
func (c *Config) Respondents() []AgentConfig {
	all := c.Reviewers()
	if len(c.Ask.Respondents) == 0 {
		return all
	}
	byID := make(map[string]AgentConfig, len(all))
	for _, a := range all {
		byID[a.ID] = a
	}
	var out []AgentConfig
	for _, id := range c.Ask.Respondents {
		if a, ok := byID[id]; ok {
			out = append(out, a)
		}
	}
	return out
}

// LoopWriter returns the agent that writes the comments of `conclave loop`:
// the one named in loop.writer, or the lead.
func (c *Config) LoopWriter() AgentConfig {
	for _, a := range c.Agents {
		if c.Loop.Writer != "" && a.ID == c.Loop.Writer {
			return a
		}
	}
	return c.Lead()
}

// AskUsesLead reports whether the lead consolidates the answers.
func (c *Config) AskUsesLead() bool { return boolValue(c.Ask.UseLead, true) }

// PlanUsesLead reports whether the lead consolidates the plans.
func (c *Config) PlanUsesLead() bool { return boolValue(c.Plan.UseLead, true) }

// TriageUsesLead reports whether the lead consolidates the triage batch.
func (c *Config) TriageUsesLead() bool { return boolValue(c.Triage.UseLead, true) }

// Reviewers returns the agents with the reviewer role, in configuration order.
func (c *Config) Reviewers() []AgentConfig {
	var out []AgentConfig
	for _, a := range c.Agents {
		if a.Role == RoleReviewer {
			out = append(out, a)
		}
	}
	return out
}

// Lead returns the lead agent. Validate guarantees exactly one exists.
func (c *Config) Lead() AgentConfig {
	for _, a := range c.Agents {
		if a.Role == RoleLead {
			return a
		}
	}
	return AgentConfig{}
}

// EffectiveTimeout returns the agent timeout, falling back to the review defaults.
func (c *Config) EffectiveTimeout(a AgentConfig) time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}
	if a.Role == RoleLead {
		return c.Review.LeadTimeout
	}
	return c.Review.AgentTimeout
}

// EffectiveMaxOutputBytes returns the stdout/stderr cap for an agent.
func (c *Config) EffectiveMaxOutputBytes(a AgentConfig) int64 {
	if a.MaxOutputBytes > 0 {
		return a.MaxOutputBytes
	}
	return c.Review.Limits.MaxOutputBytes
}

// InheritsEnv reports whether the agent inherits the parent environment.
func (a AgentConfig) InheritsEnv() bool {
	return a.InheritEnv == nil || *a.InheritEnv
}

func boolValue(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// IncludeIssues reports whether associated issues are collected.
func (c *Config) IncludeIssues() bool { return boolValue(c.Review.Include.AssociatedIssues, true) }

// IncludeDiscussion reports whether pull request comments and reviews are collected.
func (c *Config) IncludeDiscussion() bool { return boolValue(c.Review.Include.Discussion, true) }

// IncludeChangedFiles reports whether the changed file list is given to agents.
func (c *Config) IncludeChangedFiles() bool { return boolValue(c.Review.Include.ChangedFiles, true) }

// IncludeDiff reports whether the diff is given to agents.
func (c *Config) IncludeDiff() bool { return boolValue(c.Review.Include.Diff, true) }

// InlineDiffBytes returns the size up to which the diff is inlined in the
// reviewer prompt.
func (c *Config) InlineDiffBytes() int64 {
	if c.Review.Limits.MaxInlineDiffBytes <= 0 {
		return DefaultMaxInlineDiffBytes
	}
	return c.Review.Limits.MaxInlineDiffBytes
}

// ReviewReportGrace returns how long past its timeout a reviewer that ran out
// of time is given to convert its transcript into a report.
func (c *Config) ReviewReportGrace() time.Duration {
	if c.Review.ReportGrace == nil {
		return DefaultReportGrace
	}
	return *c.Review.ReportGrace
}

// ReviewQuorum returns how many of total reviewers must have reported
// before the others are given the straggler grace.
func (c *Config) ReviewQuorum(total int) int {
	if c.Review.Quorum <= 0 {
		return total - 1
	}
	return c.Review.Quorum
}

// ReviewStragglerGrace returns how long the reviewers still running get once
// the quorum is reached; 0 waits for every reviewer.
func (c *Config) ReviewStragglerGrace() time.Duration {
	if c.Review.StragglerGrace == nil {
		return DefaultStragglerGrace
	}
	return *c.Review.StragglerGrace
}

// ReviewReportRetries returns how many times a reviewer without a usable
// report is run again.
func (c *Config) ReviewReportRetries() int {
	if c.Review.ReportRetries == nil {
		return DefaultReportRetries
	}
	return *c.Review.ReportRetries
}

// ReviewAPIRetries returns how many times a reviewer whose model could not be
// reached is run again.
func (c *Config) ReviewAPIRetries() int {
	if c.Review.APIRetries == nil {
		return DefaultAPIRetries
	}
	return *c.Review.APIRetries
}

// ReviewAPIRetryDelay returns the pause before a reviewer whose model could
// not be reached is run again.
func (c *Config) ReviewAPIRetryDelay() time.Duration {
	if c.Review.APIRetryDelay == nil {
		return DefaultAPIRetryDelay
	}
	return *c.Review.APIRetryDelay
}

// CIEnabled reports whether the checks of the pull request are read.
func (c *Config) CIEnabled() bool { return boolValue(c.CI.Enabled, true) }

// CIMaxWait returns how long the loop waits for the checks of a head.
func (c *Config) CIMaxWait() time.Duration {
	if c.CI.MaxWait == nil {
		return DefaultCIMaxWait
	}
	return *c.CI.MaxWait
}

// ShowAttribution reports whether reviewer attribution is rendered.
func (c *Config) ShowAttribution() bool { return boolValue(c.Output.ShowAttribution, true) }

// ShowFailedAgents reports whether failed agents are rendered.
func (c *Config) ShowFailedAgents() bool { return boolValue(c.Output.ShowFailedAgents, true) }
