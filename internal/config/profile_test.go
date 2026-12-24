package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const profilesYAML = `
version: 1
inherits: false
profile: go
forge: {provider: github}
vars: {lead_model: opus, flag: "true"}
profiles:
  go:
    vars: {provider: "opencode-go/"}
  xolo: &xolo
    vars: {provider: "xolo/opencode-"}
  xolo-no-claude:
    <<: *xolo
    review: {agent_timeout: 5m}
    agents:
      - {id: claude, disabled: true}
      - {id: lead, model: "", command: [pi, "${vars.provider}deepseek"], output: pi-json}
  empty:
agents:
  - {id: rev, role: reviewer, command: [pi, --model, "${vars.provider}deepseek", "${HOME}", "{worktree}"], environment: {X: "${vars.flag}"}}
  - {id: claude, role: reviewer, command: [claude]}
  - {id: lead, role: lead, model: "${vars.lead_model}", command: [claude, --model, "${vars.lead_model}"]}
`

func agentByID(cfg *Config, id string) AgentConfig {
	for _, a := range cfg.Agents {
		if a.ID == id {
			return a
		}
	}
	return AgentConfig{}
}

func TestLoadProfile(t *testing.T) {
	p := filepath.Join(t.TempDir(), DefaultFileName)
	writeConfig(t, p, profilesYAML)

	// Without a name, the configuration's own profile key decides.
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profile != "go" || strings.Join(cfg.ProfileNames, ",") != "empty,go,xolo,xolo-no-claude" {
		t.Errorf("profile %q, declared %v", cfg.Profile, cfg.ProfileNames)
	}
	rev := agentByID(cfg, "rev")
	// Only ${vars.*} is replaced; a value that reads as a boolean stays text.
	if strings.Join(rev.Command, " ") != "pi --model opencode-go/deepseek ${HOME} {worktree}" || rev.Environment["X"] != "true" {
		t.Errorf("rev: %+v", rev)
	}
	if lead := cfg.Lead(); lead.Model != "opus" || strings.Join(lead.Command, " ") != "claude --model opus" {
		t.Errorf("lead: %+v", lead)
	}

	// A name given wins over the key, and the profile over the agents. The
	// merge key brings the variable, which wins over nothing it should not.
	cfg, err = LoadProfile(p, "xolo-no-claude")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(agentByID(cfg, "rev").Command, " "); !strings.Contains(got, "xolo/opencode-deepseek") {
		t.Errorf("rev: %s", got)
	}
	if len(cfg.Agents) != 2 || cfg.Review.AgentTimeout != 5*time.Minute {
		t.Errorf("agents %+v, timeout %v", cfg.Agents, cfg.Review.AgentTimeout)
	}
	if lead := cfg.Lead(); lead.Model != "" || lead.Output != OutputPiJSON || strings.Join(lead.Command, " ") != "pi xolo/opencode-deepseek" {
		t.Errorf("lead: %+v", lead)
	}

	// An empty profile exists and changes nothing: here a variable misses.
	if _, err := LoadProfile(p, "empty"); err == nil || !strings.Contains(err.Error(), `profile "empty": agents[rev].command[2]: ${vars.provider} is not declared in vars`) {
		t.Errorf("a missing variable: %v", err)
	}
	if _, err := LoadProfile(p, "nope"); err == nil || !strings.Contains(err.Error(), "the profiles are: empty, go, xolo, xolo-no-claude") {
		t.Errorf("an unknown profile: %v", err)
	}
	writeConfig(t, p, strings.Replace(profilesYAML, "profile: go\n", "", 1))
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "no profile is selected, the profiles are: empty") {
		t.Errorf("no profile selected: %v", err)
	}
}

func TestLoadProfileWinsOverTheNearestFile(t *testing.T) {
	top := t.TempDir()
	writeConfig(t, filepath.Join(top, DefaultFileName), profilesYAML)
	project := filepath.Join(top, "project", DefaultFileName)
	// The project's profile key wins over the inherited one, its fields
	// over the inherited fields, and the profile over both. A profile the
	// two files declare merges like the rest.
	writeConfig(t, project, `
profile: xolo-no-claude
vars: {provider: "project/"}
review: {agent_timeout: 7m, lead_timeout: 8m}
profiles:
  xolo-no-claude: {review: {lead_timeout: 9m}}
`)
	cfg, err := Load(project)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profile != "xolo-no-claude" || cfg.Review.AgentTimeout != 5*time.Minute || cfg.Review.LeadTimeout != 9*time.Minute {
		t.Errorf("profile %q, review %+v", cfg.Profile, cfg.Review)
	}
	if got := agentByID(cfg, "rev").Command[2]; got != "xolo/opencode-deepseek" {
		t.Errorf("model: %s", got)
	}
}

func TestLoadRefusesProfileMistakes(t *testing.T) {
	const base = "inherits: false\n" + validYAML
	cases := map[string]struct{ yaml, want string }{
		"unknown field":        {base + "profiles: {a: {agnets: []}}\n", "field agnets not found"},
		"nested profiles":      {base + "profiles: {a: {profiles: {}}}\n", "field profiles not found"},
		"duplicate agent":      {base + "profiles: {a: {agents: [{id: rev}, {id: rev}]}}\n", "profiles.a.agents[rev].id: duplicate"},
		"profile name":         {base + "profiles: {\"a b\": {}}\n", `profiles: name "a b"`},
		"variable name":        {base + "vars: {\"a.b\": x}\n", `vars: name "a.b"`},
		"variable of variable": {base + "profiles: {a: {vars: {x: \"${vars.y}\"}}}\n", "profiles.a.vars.x: a variable cannot refer"},
		"no profiles":          {base + "profile: a\n", "there are no profiles"},
		"undeclared":           {base + "loop: {writer: \"${vars.x}\"}\n", "loop.writer: ${vars.x} is not declared"},
		"not closed":           {base + "loop: {writer: \"${vars.x\"}\n", "is not closed"},
		"in a key":             {base + "vars: {x: a}\ntriage: {labels: {describe: {\"${vars.x}\": b}}}\n", "cannot be used in a key"},
		"in an agent id":       {strings.Replace(base, "id: rev", "id: \"${vars.x}\"", 1) + "vars: {x: rev}\n", "cannot be used in an agent id"},
		"in a number":          {base + "vars: {x: 3}\nplan: {max_parallel: \"${vars.x}\"}\n", "cannot unmarshal"},
	}
	for name, c := range cases {
		p := filepath.Join(t.TempDir(), DefaultFileName)
		writeConfig(t, p, c.yaml)
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

// The agents of a profile two files declare merge by id, like the agents of
// the files themselves.
func TestLoadMergesTheAgentsOfAProfileById(t *testing.T) {
	top := t.TempDir()
	writeConfig(t, filepath.Join(top, DefaultFileName), profilesYAML)
	project := filepath.Join(top, "project", DefaultFileName)
	writeConfig(t, project, "profiles: {xolo-no-claude: {agents: [{id: lead, model: project}]}}\n")
	cfg, err := LoadProfile(project, "xolo-no-claude")
	if err != nil {
		t.Fatal(err)
	}
	if lead := cfg.Lead(); lead.Model != "project" || lead.Command[0] != "pi" {
		t.Errorf("lead: %+v", lead)
	}
	if agentByID(cfg, "claude").ID != "" {
		t.Error("the agent the inherited profile disables still runs")
	}
}

// Only the agent's own id is out of reach of the variables.
func TestLoadReplacesAVariableInAnEnvironmentNamedID(t *testing.T) {
	p := filepath.Join(t.TempDir(), DefaultFileName)
	writeConfig(t, p, "inherits: false\nvars: {x: v}\n"+strings.Replace(validYAML, "command: [echo]", "command: [echo]\n    environment: {id: \"${vars.x}\"}", 1))
	cfg, err := Load(p)
	if err != nil || agentByID(cfg, "rev").Environment["id"] != "v" {
		t.Errorf("environment: %v", err)
	}
}

// A merge key's fields are the file's own: they win over the inherited ones,
// and lose to the fields written next to the key.
func TestLoadMergeKeysWinOverTheInheritedFile(t *testing.T) {
	top := t.TempDir()
	writeConfig(t, filepath.Join(top, DefaultFileName), "inherits: false\n"+validYAML)
	project := filepath.Join(top, "project", DefaultFileName)
	writeConfig(t, project, `
agents:
  - &a {id: rev2, role: reviewer, model: a, command: [a]}
  - &b {id: rev3, role: reviewer, model: b, command: [b], output: pi-json}
  - {<<: [*a, *b], id: rev, model: own}
`)
	cfg, err := Load(project)
	if err != nil {
		t.Fatal(err)
	}
	if rev := agentByID(cfg, "rev"); rev.Command[0] != "a" || rev.Model != "own" || rev.Output != OutputPiJSON {
		t.Errorf("rev: %+v", rev)
	}
}
