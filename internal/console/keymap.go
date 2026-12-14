package console

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// qcodes is the set of QEMU QKeyCode names accepted as raw keys.
var qcodes = buildQcodeSet()

// charChords maps each typeable character to its US-layout qcode chord.
var charChords = buildCharChords()

// keyAliases maps friendly key names to qcodes.
var keyAliases = map[string]string{
	"enter":     "ret",
	"return":    "ret",
	"escape":    "esc",
	"del":       "delete",
	"ins":       "insert",
	"pageup":    "pgup",
	"pagedown":  "pgdn",
	"bksp":      "backspace",
	"space":     "spc",
	"capslock":  "caps_lock",
	"printscrn": "print",
}

// modifierCodes maps modifier names, as written before a '-' in a key
// specification, to their qcodes.
var modifierCodes = map[string]string{
	"ctrl":    "ctrl",
	"control": "ctrl",
	"shift":   "shift",
	"alt":     "alt",
	"meta":    "meta_l",
	"super":   "meta_l",
	"win":     "meta_l",
}

func buildQcodeSet() map[string]struct{} {
	const names = `unmapped shift shift_r alt alt_r ctrl ctrl_r menu esc
		1 2 3 4 5 6 7 8 9 0 minus equal backspace tab
		q w e r t y u i o p bracket_left bracket_right ret
		a s d f g h j k l semicolon apostrophe grave_accent backslash
		z x c v b n m comma dot slash asterisk spc caps_lock
		f1 f2 f3 f4 f5 f6 f7 f8 f9 f10 f11 f12
		f13 f14 f15 f16 f17 f18 f19 f20 f21 f22 f23 f24
		num_lock scroll_lock kp_divide kp_multiply kp_subtract kp_add
		kp_enter kp_decimal sysrq kp_0 kp_1 kp_2 kp_3 kp_4 kp_5 kp_6 kp_7
		kp_8 kp_9 less print home pgup pgdn end left up down right insert
		delete stop again props undo front copy open paste find cut lf help
		meta_l meta_r compose pause ro hiragana henkan yen muhenkan
		katakanahiragana kp_comma kp_equals power sleep wake audionext
		audioprev audiostop audioplay audiomute volumeup volumedown
		mediaselect mail calculator computer ac_home ac_back ac_forward
		ac_refresh ac_bookmarks lang1 lang2`
	set := make(map[string]struct{})
	for _, n := range strings.Fields(names) {
		set[n] = struct{}{}
	}
	return set
}

func buildCharChords() map[rune][]string {
	m := make(map[rune][]string, 100)
	for c := 'a'; c <= 'z'; c++ {
		m[c] = []string{string(c)}
		m[unicode.ToUpper(c)] = []string{"shift", string(c)}
	}
	symbols := []struct {
		plain, shifted rune
		code           string
	}{
		{'`', '~', "grave_accent"},
		{'1', '!', "1"},
		{'2', '@', "2"},
		{'3', '#', "3"},
		{'4', '$', "4"},
		{'5', '%', "5"},
		{'6', '^', "6"},
		{'7', '&', "7"},
		{'8', '*', "8"},
		{'9', '(', "9"},
		{'0', ')', "0"},
		{'-', '_', "minus"},
		{'=', '+', "equal"},
		{'[', '{', "bracket_left"},
		{']', '}', "bracket_right"},
		{'\\', '|', "backslash"},
		{';', ':', "semicolon"},
		{'\'', '"', "apostrophe"},
		{',', '<', "comma"},
		{'.', '>', "dot"},
		{'/', '?', "slash"},
	}
	for _, s := range symbols {
		m[s.plain] = []string{s.code}
		m[s.shifted] = []string{"shift", s.code}
	}
	m[' '] = []string{"spc"}
	m['\n'] = []string{"ret"}
	m['\t'] = []string{"tab"}
	return m
}

// ErrEmptyKey is returned by ParseKey for an empty specification or one with
// an empty token, such as "ctrl-" or "ctrl--x".
var ErrEmptyKey = errors.New("console: empty key")

// ParseKey converts a key specification into the qcodes of one chord.
//
// A specification is zero or more modifiers joined to a key with '-', such as
// "ctrl-a", "shift-tab" or "ctrl-alt-delete". Modifiers are ctrl, shift, alt
// and meta (also control, super and win) and are matched case-insensitively.
// The key is one of:
//
//   - a single printable character, matched case-sensitively, so "ctrl-C"
//     yields ctrl+shift+c and "-" or "ctrl--" name the minus key;
//   - a friendly name: enter/return, esc/escape, del, ins, pgup/pageup,
//     pgdn/pagedown, bksp, space, capslock;
//   - any raw QEMU qcode, such as "ret", "f1", "up", "kp_enter" or "shift_r".
//
// Modifiers come first in the result, in the order given, with duplicates
// removed. An unknown modifier or key returns an error that names it.
func ParseKey(spec string) ([]string, error) {
	if spec == "" {
		return nil, ErrEmptyKey
	}

	var body, key string
	switch {
	case len(spec) == 1:
		key = spec
	case strings.HasSuffix(spec, "--"):
		body, key = spec[:len(spec)-2], "-"
	default:
		if i := strings.LastIndex(spec, "-"); i >= 0 {
			body, key = spec[:i], spec[i+1:]
		} else {
			key = spec
		}
	}
	if key == "" {
		return nil, fmt.Errorf("%w in %q", ErrEmptyKey, spec)
	}

	var chord []string
	add := func(codes ...string) {
		for _, c := range codes {
			if !slices.Contains(chord, c) {
				chord = append(chord, c)
			}
		}
	}

	if body != "" {
		for _, tok := range strings.Split(body, "-") {
			if tok == "" {
				return nil, fmt.Errorf("%w in %q", ErrEmptyKey, spec)
			}
			code, ok := modifierCodes[strings.ToLower(tok)]
			if !ok {
				return nil, fmt.Errorf("console: unknown modifier %q in key %q", tok, spec)
			}
			add(code)
		}
	}

	codes, err := resolveKey(key)
	if err != nil {
		return nil, fmt.Errorf("console: unknown key %q in %q", key, spec)
	}
	add(codes...)
	return chord, nil
}

// resolveKey maps the final token of a key specification to qcodes.
func resolveKey(tok string) ([]string, error) {
	if r := []rune(tok); len(r) == 1 {
		if c, ok := charChords[r[0]]; ok {
			return c, nil
		}
		return nil, errors.New("no mapping")
	}
	lower := strings.ToLower(tok)
	if a, ok := keyAliases[lower]; ok {
		return []string{a}, nil
	}
	if m, ok := modifierCodes[lower]; ok {
		return []string{m}, nil
	}
	if _, ok := qcodes[lower]; ok {
		return []string{lower}, nil
	}
	return nil, errors.New("no mapping")
}

// CharChord returns the US-layout qcode chord that types r, and false if r
// has no mapping.
func CharChord(r rune) ([]string, bool) {
	c, ok := charChords[r]
	if !ok {
		return nil, false
	}
	return append([]string(nil), c...), true
}

// TypeString converts text into one qcode chord per character using the US
// layout. '\n' types ret and '\t' types tab. A character with no mapping,
// including '\r' and non-ASCII letters, returns an error naming it and its
// byte offset.
func TypeString(s string) ([][]string, error) {
	chords := make([][]string, 0, len(s))
	for i, r := range s {
		c, ok := CharChord(r)
		if !ok {
			return nil, fmt.Errorf("console: cannot type character %q at offset %d: no US key mapping", r, i)
		}
		chords = append(chords, c)
	}
	return chords, nil
}
