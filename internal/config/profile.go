package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ProfileEnv is the environment variable naming the profile to apply when the
// command line names none.
const ProfileEnv = "CONCLAVE_PROFILE"

// varPrefix opens a reference to a configuration variable, ${vars.name}. The
// namespace keeps it apart from a shell's ${NAME} in an agent's command and
// from the {worktree} placeholder.
const varPrefix = "${vars."

var varNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// Profile is a fragment of configuration, merged over the rest when it is the
// one selected, the way a nearer file is merged over the ones it inherits. It
// holds everything a file does except what says how the files are read
// (version, inherits) and the profiles themselves.
type Profile struct {
	Vars    map[string]string `yaml:"vars"`
	EnvFile string            `yaml:"env_file"`
	Forge   ForgeConfig       `yaml:"forge"`
	Review  ReviewConfig      `yaml:"review"`
	Triage  TriageConfig      `yaml:"triage"`
	Plan    PlanConfig        `yaml:"plan"`
	Ask     AskConfig         `yaml:"ask"`
	Loop    LoopConfig        `yaml:"loop"`
	CI      CIConfig          `yaml:"ci"`
	Output  OutputConfig      `yaml:"output"`
	Agents  []AgentConfig     `yaml:"agents"`
}

// checkProfiles checks what one file declares of variables and profiles, so
// that a mistake is reported against that file and whichever profile is
// selected.
func checkProfiles(cfg *Config) error {
	if err := checkVars("vars", cfg.Vars); err != nil {
		return err
	}
	for _, name := range sortedKeys(cfg.Profiles) {
		if !agentIDRe.MatchString(name) {
			return fmt.Errorf("profiles: name %q must match %s", name, agentIDRe)
		}
		p := cfg.Profiles[name]
		if err := checkVars("profiles."+name+".vars", p.Vars); err != nil {
			return err
		}
		if err := checkDuplicateIDs(p.Agents); err != nil {
			return fmt.Errorf("profiles.%s.%w", name, err)
		}
	}
	return nil
}

func checkVars(path string, vars map[string]string) error {
	for _, name := range sortedKeys(vars) {
		if !varNameRe.MatchString(name) {
			return fmt.Errorf("%s: name %q must match %s", path, name, varNameRe)
		}
		if strings.Contains(vars[name], varPrefix) {
			return fmt.Errorf("%s.%s: a variable cannot refer to another one", path, name)
		}
	}
	return nil
}

// checkDuplicateIDs refuses two agents with the same id in one list. Agents
// merge by id: the two would be folded into one by the merge, where the merged
// validation can no longer see them.
func checkDuplicateIDs(agents []AgentConfig) error {
	ids := map[string]bool{}
	for _, a := range agents {
		if a.ID != "" && ids[a.ID] {
			return fmt.Errorf("agents[%s].id: duplicate", a.ID)
		}
		ids[a.ID] = true
	}
	return nil
}

// resolveProfile merges the selected profile over root, the merged document,
// then replaces the variables, in place. An empty name selects the one the
// document's own profile key names, if any. The profile comes last, over the
// nearest file, so that selecting one always has its effect. It returns the
// name of the profile applied and the names of the ones declared; root is left
// without the keys that served to choose.
func resolveProfile(root *yaml.Node, name string) (string, []string, error) {
	if own := takeKey(root, "profile"); name == "" && own != nil {
		if err := own.Decode(&name); err != nil {
			return "", nil, fmt.Errorf("profile: %w", err)
		}
	}
	profiles := takeKey(root, "profiles")
	var declared []string
	var selected *yaml.Node
	if profiles != nil {
		for i := 0; i+1 < len(profiles.Content); i += 2 {
			declared = append(declared, profiles.Content[i].Value)
			if profiles.Content[i].Value == name {
				selected = profiles.Content[i+1]
			}
		}
	}
	slices.Sort(declared)
	if name != "" {
		if selected == nil {
			if len(declared) == 0 {
				return "", nil, fmt.Errorf("profile %q is not declared: there are no profiles", name)
			}
			return "", nil, fmt.Errorf("profile %q is not declared, the profiles are: %s", name, strings.Join(declared, ", "))
		}
		// A profile with nothing in it is a null, not a mapping: it
		// changes nothing.
		if selected.Kind == yaml.MappingNode {
			merge(root, selected, "")
		}
	}
	vars := map[string]string{}
	if n := takeKey(root, "vars"); n != nil {
		if err := n.Decode(&vars); err != nil {
			return "", nil, fmt.Errorf("vars: %w", err)
		}
	}
	if err := substitute(root, vars, ""); err != nil {
		if name == "" && len(declared) > 0 {
			return "", nil, fmt.Errorf("%w (no profile is selected, the profiles are: %s)", err, strings.Join(declared, ", "))
		}
		if name != "" {
			return "", nil, fmt.Errorf("profile %q: %w", name, err)
		}
		return "", nil, err
	}
	return name, declared, nil
}

// substitute replaces the variables in every value under n. An agent's id is
// left out: it is what the files and the profile are merged by, before any
// variable has a value.
func substitute(n *yaml.Node, vars map[string]string, path string) error {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			at := key.Value
			if path != "" {
				at = path + "." + key.Value
			}
			if strings.Contains(key.Value, varPrefix) {
				return fmt.Errorf("%s: a variable cannot be used in a key", at)
			}
			if key.Value == "id" && strings.HasPrefix(path, "agents[") && strings.Contains(value.Value, varPrefix) {
				return fmt.Errorf("%s: a variable cannot be used in an agent id", at)
			}
			if err := substitute(value, vars, at); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, item := range n.Content {
			at := fmt.Sprintf("%s[%d]", path, i)
			if id := agentID(item); path == "agents" && id != "" {
				at = fmt.Sprintf("agents[%s]", id)
			}
			if err := substitute(item, vars, at); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if !strings.Contains(n.Value, varPrefix) {
			return nil
		}
		value, err := expandVars(n.Value, vars)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		// Quoted, so that a value such as "true" or "1" stays the string
		// it was declared as.
		n.Value, n.Tag, n.Style = value, "!!str", yaml.DoubleQuotedStyle
	}
	return nil
}

// expandVars replaces each ${vars.name} of s. The values are not read again:
// a variable never refers to another one.
func expandVars(s string, vars map[string]string) (string, error) {
	var out strings.Builder
	for {
		before, rest, found := strings.Cut(s, varPrefix)
		out.WriteString(before)
		if !found {
			return out.String(), nil
		}
		name, after, closed := strings.Cut(rest, "}")
		if !closed {
			return "", errors.New(varPrefix + " is not closed by a }")
		}
		value, ok := vars[name]
		if !ok {
			return "", fmt.Errorf("%s%s} is not declared in vars", varPrefix, name)
		}
		out.WriteString(value)
		s = after
	}
}

// takeKey removes key from the mapping n and returns its value, nil when it
// is absent.
func takeKey(n *yaml.Node, key string) *yaml.Node {
	i := mappingIndex(n, key)
	if i < 0 {
		return nil
	}
	value := n.Content[i+1]
	n.Content = slices.Delete(n.Content, i, i+2)
	return value
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
