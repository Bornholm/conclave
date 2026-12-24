package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// DefaultEnvFile is the env file read when env_file is not set.
const DefaultEnvFile = ".env"

// EnvReport is what LoadEnv did with the env file.
type EnvReport struct {
	// File is the absolute path of the env file read, empty when there was
	// none.
	File string
	// Set lists the variables taken from the file, Kept the ones the
	// environment already held, which win, and Refused the protected ones,
	// which a file in the working directory may not set.
	Set, Kept, Refused []string
	// Ignored says why the default .env was not loaded: it cannot be read,
	// or does not parse, most likely written for another tool. Nothing was
	// set from it.
	Ignored error
}

// LoadEnv reads the env file into the process environment, so that the
// forge token and the agents' credentials can live next to the project. A
// variable already set to a value is left alone. The file is trusted as
// much as the .conclave.yaml of the working directory, which declares the
// agents' commands.
//
// The default .env is optional: missing, nothing happens, and when it cannot
// be read or does not parse it is ignored and Env.Ignored says why. A file env_file names,
// other than .env, must exist and parse.
func (c *Config) LoadEnv() error {
	report, vars, err := c.readEnv()
	if err != nil {
		return err
	}
	abs := report.File
	for _, v := range vars {
		// Windows names are case-insensitive: git_dir is GIT_DIR there.
		if upper := strings.ToUpper(v.Key); IsProtectedEnv(upper) || strings.HasPrefix(upper, "GIT_") {
			report.Refused = append(report.Refused, v.Key)
			continue
		}
		// A blank variable is unset as far as the token is concerned:
		// the file's value counts.
		if strings.TrimSpace(os.Getenv(v.Key)) != "" {
			report.Kept = append(report.Kept, v.Key)
			continue
		}
		if err := os.Setenv(v.Key, v.Value); err != nil {
			return fmt.Errorf("env_file %s: %s: %w", abs, v.Key, err)
		}
		report.Set = append(report.Set, v.Key)
	}
	c.Env = report
	return nil
}

// CheckEnv reports the error LoadEnv would stop on, without setting anything.
func (c *Config) CheckEnv() error {
	_, _, err := c.readEnv()
	return err
}

// readEnv reads the env file and returns its variables, with a report that
// names it and, for the default one, says why it was ignored. The report is
// empty when there is no file.
func (c *Config) readEnv() (EnvReport, []EnvVar, error) {
	name := c.EnvFile
	if name == "" {
		name = DefaultEnvFile
	}
	abs, err := filepath.Abs(name)
	if err != nil {
		return EnvReport{}, nil, fmt.Errorf("env_file %q: %w", name, err)
	}
	def, err := filepath.Abs(DefaultEnvFile)
	if err != nil {
		return EnvReport{}, nil, fmt.Errorf("env_file %q: %w", DefaultEnvFile, err)
	}
	optional := abs == def
	data, err := os.ReadFile(abs)
	if errors.Is(err, fs.ErrNotExist) && optional {
		return EnvReport{}, nil, nil
	}
	var vars []EnvVar
	if err == nil {
		vars, err = ParseEnv(data)
	}
	if err != nil && !optional {
		return EnvReport{}, nil, fmt.Errorf("env_file %s: %w", abs, err)
	}
	return EnvReport{File: abs, Ignored: err}, vars, nil
}

// EnvVar is one KEY=VALUE line of an env file.
type EnvVar struct {
	Key, Value string
}

// ParseEnv reads env file lines: KEY=VALUE, an optional "export " before
// the key, blank lines and # comments. A value in single quotes is taken as
// it is, one in double quotes understands \n, \r, \t, \" and \\ and keeps
// any other backslash, and an unquoted one ends at a # that follows a
// space or a tab. Variables are not expanded, and a NUL byte, which no
// environment can hold, is refused. A key given twice keeps its last value.
func ParseEnv(data []byte) ([]EnvVar, error) {
	var vars []EnvVar
	index := map[string]int{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if n == 1 {
			line = strings.TrimPrefix(line, "\uFEFF")
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, raw, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !envNameRe.MatchString(key) {
			return nil, fmt.Errorf("line %d: want KEY=VALUE", n)
		}
		value, err := parseEnvValue(raw)
		if err != nil {
			return nil, fmt.Errorf("line %d: %s: %w", n, key, err)
		}
		if strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("line %d: %s: a NUL byte", n, key)
		}
		if i, ok := index[key]; ok {
			vars[i].Value = value
			continue
		}
		index[key] = len(vars)
		vars = append(vars, EnvVar{Key: key, Value: value})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("a line over 1 MiB: %w", err)
	}
	return vars, nil
}

func parseEnvValue(raw string) (string, error) {
	// The comment is cut before the value is trimmed: "KEY= # note" is an
	// empty value, not "# note", while "KEY=#x" is "#x".
	if t := strings.TrimLeft(raw, " \t"); t != raw && strings.HasPrefix(t, "#") {
		return "", nil
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	switch q := raw[0]; q {
	case '\'', '"':
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			switch {
			case c == q:
				if rest := strings.TrimSpace(raw[i+1:]); rest != "" && !strings.HasPrefix(rest, "#") {
					return "", errors.New("text after the closing quote")
				}
				return b.String(), nil
			case c == '\\' && q == '"' && i+1 < len(raw):
				i++
				switch raw[i] {
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				case 'r':
					b.WriteByte('\r')
				case '"', '\\':
					b.WriteByte(raw[i])
				default:
					// C:\Users stays C:\Users.
					b.WriteByte('\\')
					b.WriteByte(raw[i])
				}
			default:
				b.WriteByte(c)
			}
		}
		return "", errors.New("unclosed quote")
	}
	for i := 1; i < len(raw); i++ {
		if raw[i] == '#' && (raw[i-1] == ' ' || raw[i-1] == '\t') {
			raw = raw[:i]
			break
		}
	}
	return strings.TrimSpace(raw), nil
}
