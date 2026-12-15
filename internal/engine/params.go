package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Params are the resolved parameters of an action or assertion. Their
// accessors convert strings, as values that came from env or os
// references are strings.
type Params map[string]any

// Has reports whether name was given.
func (p Params) Has(name string) bool {
	_, ok := p[name]
	return ok
}

// String returns a string parameter, or def when it is absent.
func (p Params) String(name, def string) (string, error) {
	v, ok := p[name]
	if !ok {
		return def, nil
	}
	switch t := v.(type) {
	case string:
		return t, nil
	case int, int64, float64, bool:
		return fmt.Sprint(t), nil
	}
	return "", fmt.Errorf("parameter %s must be a string", name)
}

// Int returns an integer parameter, or def when it is absent.
func (p Params) Int(name string, def int) (int, error) {
	v, ok := p[name]
	if !ok {
		return def, nil
	}
	n, ok := asInt(v)
	if !ok {
		return 0, fmt.Errorf("parameter %s must be an integer, not %v", name, v)
	}
	return n, nil
}

// Bool returns a boolean parameter, or def when it is absent.
func (p Params) Bool(name string, def bool) (bool, error) {
	v, ok := p[name]
	if !ok {
		return def, nil
	}
	switch t := v.(type) {
	case bool:
		return t, nil
	case string:
		if b, err := strconv.ParseBool(t); err == nil {
			return b, nil
		}
	}
	return false, fmt.Errorf("parameter %s must be true or false, not %v", name, v)
}

// Duration returns a duration parameter, or def when it is absent.
func (p Params) Duration(name string, def time.Duration) (time.Duration, error) {
	v, ok := p[name]
	if !ok {
		return def, nil
	}
	d, err := asDuration(v)
	if err != nil {
		return 0, fmt.Errorf("parameter %s %w", name, err)
	}
	return d, nil
}

// StringMap returns a mapping parameter with its values as strings.
func (p Params) StringMap(name string) (map[string]string, error) {
	v, ok := p[name]
	if !ok || v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("parameter %s must be a mapping", name)
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		switch t := val.(type) {
		case string:
			out[k] = t
		case int, int64, float64, bool:
			out[k] = fmt.Sprint(t)
		default:
			return nil, fmt.Errorf("parameter %s: %s must be a single value", name, k)
		}
	}
	return out, nil
}

// IntList returns an integer-or-list parameter as a list.
func (p Params) IntList(name string) ([]int, error) {
	l, err := asIntList(p[name])
	if err != nil {
		return nil, fmt.Errorf("parameter %s %w", name, err)
	}
	return l, nil
}

func asInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		if t == float64(int(t)) {
			return int(t), true
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func asIntList(v any) ([]int, error) {
	if n, ok := asInt(v); ok {
		return []int{n}, nil
	}
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, fmt.Errorf("must be an integer or a non-empty list of integers")
	}
	out := make([]int, 0, len(list))
	for _, item := range list {
		n, ok := asInt(item)
		if !ok {
			return nil, fmt.Errorf("must be an integer or a non-empty list of integers; %v is not an integer", item)
		}
		out = append(out, n)
	}
	return out, nil
}

func asDuration(v any) (time.Duration, error) {
	s, ok := v.(string)
	if !ok {
		return 0, fmt.Errorf("must be a duration with a unit, such as 30s")
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("must be a positive duration with a unit, such as 30s, not %q", s)
	}
	return d, nil
}
