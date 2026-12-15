package engine

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/bgrewell/dart/internal/procedure"
	"gopkg.in/yaml.v3"
)

// BindInputs turns the raw name=value inputs given for a run into typed
// values: each is coerced to its declared type and checked against its
// enum, defaults fill the inputs not given, and every value of a secret
// input is registered with redactor. All problems are returned together.
func BindInputs(proc *procedure.Procedure, raw map[string]string, redactor *Redactor) (map[string]any, error) {
	var errs []error
	out := map[string]any{}
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		decl := proc.Input(name)
		if decl == nil {
			errs = append(errs, fmt.Errorf("input %q is not declared by procedure %s", name, proc.ID))
			continue
		}
		v, err := coerce(decl.Type, raw[name])
		if err != nil {
			errs = append(errs, fmt.Errorf("input %s: %w", name, err))
			continue
		}
		if len(decl.Enum) > 0 && !inEnum(decl.Enum, v) {
			errs = append(errs, fmt.Errorf("input %s: %q is not one of %v", name, raw[name], decl.Enum))
			continue
		}
		out[name] = v
	}
	for _, decl := range proc.Inputs {
		if _, given := out[decl.Name]; given {
			continue
		}
		if _, bad := raw[decl.Name]; bad {
			continue
		}
		switch {
		case decl.HasDefault:
			out[decl.Name] = normalize(decl.Type, decl.Default)
		case decl.Required:
			errs = append(errs, fmt.Errorf("input %s is required (%s): pass --input %s=<value>", decl.Name, decl.Type, decl.Name))
		}
	}
	for _, decl := range proc.Inputs {
		if s, ok := out[decl.Name].(string); ok && decl.Type == procedure.TypeSecret {
			redactor.Add(s)
		}
	}
	return out, errors.Join(errs...)
}

// normalize gives a default the Go type a command-line value of its input
// type gets: int64 for integers and float64 for numbers.
func normalize(t procedure.InputType, v any) any {
	switch t {
	case procedure.TypeInteger:
		if n, ok := asInt(v); ok {
			return int64(n)
		}
	case procedure.TypeNumber:
		if f, ok := toFloat(v); ok {
			return f
		}
	}
	return v
}

// coerce converts a command-line value to an input type: integers become
// int64, numbers float64, and booleans are true or false exactly. Strings
// are kept verbatim.
func coerce(t procedure.InputType, s string) (any, error) {
	switch t {
	case procedure.TypeInteger:
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer", s)
		}
		return n, nil
	case procedure.TypeNumber:
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", s)
		}
		return f, nil
	case procedure.TypeBoolean:
		switch strings.TrimSpace(s) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, fmt.Errorf("%q is not true or false", s)
	}
	return s, nil
}

func inEnum(enum []any, v any) bool {
	for _, e := range enum {
		if looselyEqual(e, v) {
			return true
		}
	}
	return false
}

// Secrets finds secret values: first in a secrets file, then in the
// environment variable DART_SECRET_<NAME>.
type Secrets struct {
	// File holds the secrets file's values; FilePath names it for
	// messages, and is empty when no file was given.
	File     map[string]string
	FilePath string
	// LookupEnv reads the process environment.
	LookupEnv func(string) (string, bool)
}

// SecretEnvName is the environment variable a secret is read from:
// DART_SECRET_ and the name uppercased, with . and - turned into _.
func SecretEnvName(name string) string {
	return "DART_SECRET_" + strings.NewReplacer(".", "_", "-", "_").Replace(strings.ToUpper(name))
}

// secretEnvPrefix starts the name of every variable that holds a secret.
const secretEnvPrefix = "DART_SECRET_"

// RedactAll registers every secret a run could read with r: each value of
// the secrets file, and each DART_SECRET_* variable in environ (as
// os.Environ gives it), whether or not the run references it. A secret
// can reach output without a reference: typed in as an operator's name,
// in evidence, or printed by a script that read it from its environment.
func (s *Secrets) RedactAll(r *Redactor, environ []string) {
	for _, v := range s.File {
		r.Add(v)
	}
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(name, secretEnvPrefix) {
			r.Add(value)
		}
	}
}

// Get returns the secret called name.
func (s *Secrets) Get(name string) (string, error) {
	if v, ok := s.File[name]; ok {
		return v, nil
	}
	env := SecretEnvName(name)
	if s.LookupEnv != nil {
		if v, ok := s.LookupEnv(env); ok {
			return v, nil
		}
	}
	where := "no --secrets file was given"
	if s.FilePath != "" {
		where = fmt.Sprintf("it is not in the secrets file %s", s.FilePath)
	}
	return "", fmt.Errorf("secret.%s is not set: %s, and %s is not set", name, where, env)
}

// LoadSecretsFile reads a secrets file: a YAML mapping of names to single
// values.
func LoadSecretsFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("secrets file %s: %w", path, err)
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		switch t := v.(type) {
		case string:
			out[k] = t
		case int, int64, float64, bool:
			out[k] = fmt.Sprint(t)
		default:
			return nil, fmt.Errorf("secrets file %s: %s must be a single value", path, k)
		}
	}
	return out, nil
}

// looselyEqual compares values as internal/eval's json_path does: numbers
// by value, so 0 equals 0.0, and anything else by its text.
func looselyEqual(a, b any) bool {
	if x, ok := toFloat(a); ok {
		if y, ok := toFloat(b); ok {
			return x == y
		}
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// LooselyEqual is the comparison the json.* assertions use.
func LooselyEqual(a, b any) bool { return looselyEqual(a, b) }
