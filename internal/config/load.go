package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Load reads the configuration file at path, merged over the .conclave.yaml
// files of the directories above it, then defaults and validates the result.
// The farthest ancestor is merged first and the file at path last, so the
// nearest file wins; a file with "inherits: false" is the farthest one read. See
// merge for how two files combine. The profile applied is the one the
// configuration names with its profile key, if any.
func Load(path string) (*Config, error) { return LoadProfile(path, "") }

// LoadProfile is Load with the profile named merged over the files, whatever
// their profile key says. An empty name leaves the choice to that key.
func LoadProfile(path, profile string) (*Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("configuration %q: %w", path, err)
	}
	doc, inherits, _, err := readFile(abs, false)
	if err != nil {
		return nil, fmt.Errorf("configuration %q: %w", path, err)
	}
	chain := []*yaml.Node{doc}
	sources := []string{abs}
	for dir := filepath.Dir(filepath.Dir(abs)); inherits; dir = filepath.Dir(dir) {
		candidate := filepath.Join(dir, DefaultFileName)
		if candidate == abs {
			// A file at the filesystem root is not its own parent.
			break
		}
		parent, parentInherits, found, err := readFile(candidate, true)
		if err != nil {
			return nil, fmt.Errorf("configuration %q, inherited by %q: %w", candidate, path, err)
		}
		if found {
			chain = append(chain, parent)
			sources = append(sources, candidate)
			inherits = parentInherits
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	merged := chain[len(chain)-1]
	for i := len(chain) - 2; i >= 0; i-- {
		merge(merged, chain[i])
	}
	// inherits says where the search stops, for one file: it is not part of
	// the configuration they make together.
	takeKey(merged, "inherits")
	// From here the sources read the farthest first, as everywhere else.
	slices.Reverse(sources)
	fail := func(err error) error {
		if len(sources) > 1 {
			return fmt.Errorf("configuration %q, merged with %s: %w", path, strings.Join(sources[:len(sources)-1], ", "), err)
		}
		return fmt.Errorf("configuration %q: %w", path, err)
	}
	applied, declared, err := resolveProfile(merged, profile)
	if err != nil {
		return nil, fail(err)
	}
	data, err := yaml.Marshal(merged)
	if err != nil {
		return nil, fail(err)
	}
	cfg, err := Decode(bytes.NewReader(data))
	if err != nil {
		if applied != "" {
			err = fmt.Errorf("profile %q: %w", applied, err)
		}
		return nil, fail(err)
	}
	cfg.Sources = sources
	cfg.Profile, cfg.ProfileNames = applied, declared
	return cfg, nil
}

// readFile parses one configuration file on its own: unknown fields and
// another schema version are reported against the file that has them, not
// against the merged document. It returns the file's mapping and whether the
// file inherits the ones above it. An inherited file that does not exist, or
// is a directory, is not found; one that exists is checked on the descriptor
// it is read from, so the file judged is the file read.
func readFile(path string, inherited bool) (*yaml.Node, bool, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if inherited && errors.Is(err, fs.ErrNotExist) {
			return nil, false, false, nil
		}
		if inherited && errors.Is(err, fs.ErrPermission) {
			return nil, false, false, fmt.Errorf("open: %w: add inherits: false below it to stop inheriting it", err)
		}
		return nil, false, false, fmt.Errorf("open: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, false, fmt.Errorf("open: %w", err)
	}
	if inherited {
		if st.IsDir() {
			return nil, false, false, nil
		}
		if err := checkInherited(st); err != nil {
			return nil, false, false, err
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, false, false, fmt.Errorf("read: %w", err)
	}
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			// An inherited file with nothing but comments declares
			// nothing; the file loaded must say something.
			if inherited {
				return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, true, true, nil
			}
			return nil, false, false, errors.New("decode YAML: empty document")
		}
		return nil, false, false, fmt.Errorf("decode YAML: %w", err)
	}
	if cfg.Version != 0 && cfg.Version != CurrentVersion {
		return nil, false, false, fmt.Errorf("version: must be %d, got %d", CurrentVersion, cfg.Version)
	}
	if err := checkDuplicateIDs(cfg.Agents); err != nil {
		return nil, false, false, err
	}
	if err := checkProfiles(&cfg); err != nil {
		return nil, false, false, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false, false, fmt.Errorf("decode YAML: %w", err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, false, false, errors.New("decode YAML: the document must be a mapping")
	}
	// Aliases are expanded: once merged, the anchor an alias points to may
	// belong to a subtree another file replaced.
	return expandAliases(doc.Content[0]), boolValue(cfg.Inherits, true), true, nil
}

// expandAliases replaces every alias under n by a copy of the node it points
// to, so that the tree no longer depends on where its anchors are. A
// recursive anchor never gets here: no field of Config can hold itself, so
// the typed decode before it refuses one. The merge keys (<<) are replaced by
// the fields they bring: left as they are, those would yield to the fields of
// the document they are merged over instead of winning over them.
func expandAliases(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		n = expandAliases(n.Alias)
	}
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = expandAliases(child)
	}
	flattenMergeKeys(&c)
	return &c
}

// flattenMergeKeys replaces the merge keys of a mapping whose aliases are
// expanded by the fields they bring. As YAML has it, the mapping's own fields
// win over them, and the first of several merged mappings wins over the next.
func flattenMergeKeys(n *yaml.Node) {
	if n.Kind != yaml.MappingNode {
		return
	}
	var own, brought []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Tag != "!!merge" {
			own = append(own, key, value)
			continue
		}
		if value.Kind == yaml.SequenceNode {
			for _, m := range value.Content {
				brought = append(brought, m.Content...)
			}
			continue
		}
		brought = append(brought, value.Content...)
	}
	n.Content = own
	for i := 0; i+1 < len(brought); i += 2 {
		if mappingIndex(n, brought[i].Value) < 0 {
			n.Content = append(n.Content, brought[i], brought[i+1])
		}
	}
}

// merge merges src over dst, in place. A mapping merges key by key, so a file
// sets only the fields it names; anything else, a list included, replaces
// what dst had. The one exception is the agents list, the document's or a
// profile's, merged by id: an agent whose id dst already has is merged over
// it, a new one is added after. No other list goes by that name.
func merge(dst, src *yaml.Node) {
	for i := 0; i+1 < len(src.Content); i += 2 {
		key, value := src.Content[i], src.Content[i+1]
		j := mappingIndex(dst, key.Value)
		switch {
		case j < 0:
			dst.Content = append(dst.Content, key, value)
		case key.Value == "agents" && dst.Content[j+1].Kind == yaml.SequenceNode && value.Kind == yaml.SequenceNode:
			mergeAgents(dst.Content[j+1], value)
		case dst.Content[j+1].Kind == yaml.MappingNode && value.Kind == yaml.MappingNode:
			merge(dst.Content[j+1], value)
		default:
			dst.Content[j+1] = value
		}
	}
}

func mergeAgents(dst, src *yaml.Node) {
	for _, agent := range src.Content {
		id := agentID(agent)
		k := -1
		for i, a := range dst.Content {
			if id != "" && agentID(a) == id {
				k = i
				break
			}
		}
		if k < 0 || agent.Kind != yaml.MappingNode || dst.Content[k].Kind != yaml.MappingNode {
			if k < 0 {
				dst.Content = append(dst.Content, agent)
			} else {
				dst.Content[k] = agent
			}
			continue
		}
		merge(dst.Content[k], agent)
	}
}

func agentID(n *yaml.Node) string {
	if n.Kind != yaml.MappingNode {
		return ""
	}
	if i := mappingIndex(n, "id"); i >= 0 {
		return n.Content[i+1].Value
	}
	return ""
}

func mappingIndex(n *yaml.Node, key string) int {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// Decode parses a YAML document, applies defaults and validates it.
// Unknown fields are rejected so that typos are caught early.
// The profiles and the variables are left as they are: Load resolves them on
// the merged document, before decoding it.
func Decode(r io.Reader) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("decode YAML: empty document")
		}
		return nil, fmt.Errorf("decode YAML: %w", err)
	}
	if err := dropDisabled(&cfg); err != nil {
		return nil, err
	}
	applyDefaults(&cfg)
	if err := Validate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// dropDisabled leaves out the agents marked disabled. One with no command is
// only the mark, an entry of its own that matched no inherited agent: its id
// is wrong, and saying nothing would leave the agent it meant running.
func dropDisabled(cfg *Config) error {
	kept := cfg.Agents[:0]
	for _, a := range cfg.Agents {
		if !a.Disabled {
			kept = append(kept, a)
			continue
		}
		if len(a.Command) == 0 {
			return fmt.Errorf("agents[%s]: disabled, but no agent %s is declared to disable", a.ID, a.ID)
		}
		// Left out, it would only be "not a configured reviewer" there,
		// which hides why.
		for _, list := range []struct {
			field string
			ids   []string
		}{{"triage.reviewers", cfg.Triage.Reviewers}, {"plan.planners", cfg.Plan.Planners}, {"ask.respondents", cfg.Ask.Respondents}} {
			if slices.Contains(list.ids, a.ID) {
				return fmt.Errorf("agents[%s]: disabled, but %s still names it: remove it there too", a.ID, list.field)
			}
		}
		if cfg.Loop.Writer == a.ID {
			return fmt.Errorf("agents[%s]: disabled, but loop.writer still names it: remove it there too", a.ID)
		}
	}
	cfg.Agents = kept
	return nil
}
