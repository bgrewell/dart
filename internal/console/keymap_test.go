package console

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestTypeStringEveryPrintableASCII(t *testing.T) {
	for r := rune(0x20); r <= 0x7e; r++ {
		chords, err := TypeString(string(r))
		if err != nil {
			t.Errorf("TypeString(%q): %v", r, err)
			continue
		}
		if len(chords) != 1 || len(chords[0]) == 0 {
			t.Errorf("TypeString(%q) = %v, want one non-empty chord", r, chords)
			continue
		}
		for _, q := range chords[0] {
			if _, ok := qcodes[q]; !ok {
				t.Errorf("TypeString(%q) produced unknown qcode %q", r, q)
			}
		}
	}
}

func TestTypeString(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    [][]string
		wantErr string
	}{
		{name: "empty", in: "", want: [][]string{}},
		{name: "lower", in: "a", want: [][]string{{"a"}}},
		{name: "upper", in: "Z", want: [][]string{{"shift", "z"}}},
		{name: "digit", in: "7", want: [][]string{{"7"}}},
		{name: "shifted digit", in: "!", want: [][]string{{"shift", "1"}}},
		{name: "space", in: " ", want: [][]string{{"spc"}}},
		{name: "newline", in: "\n", want: [][]string{{"ret"}}},
		{name: "tab", in: "\t", want: [][]string{{"tab"}}},
		{name: "quote", in: `"`, want: [][]string{{"shift", "apostrophe"}}},
		{name: "backslash", in: `\`, want: [][]string{{"backslash"}}},
		{name: "pipe", in: "|", want: [][]string{{"shift", "backslash"}}},
		{name: "tilde", in: "~", want: [][]string{{"shift", "grave_accent"}}},
		{name: "word", in: "Hi!\n", want: [][]string{{"shift", "h"}, {"i"}, {"shift", "1"}, {"ret"}}},
		{name: "carriage return", in: "a\r", wantErr: `'\r' at offset 1`},
		{name: "non-ascii", in: "é", wantErr: `'é' at offset 0`},
		{name: "control", in: "\x01", wantErr: `'\x01'`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := TypeString(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTypeStringDoesNotShareTable(t *testing.T) {
	c, err := TypeString("A")
	if err != nil {
		t.Fatal(err)
	}
	c[0][0] = "mutated"
	again, _ := TypeString("A")
	if again[0][0] != "shift" {
		t.Fatalf("lookup table was mutated: %v", again)
	}
}

func TestParseKey(t *testing.T) {
	tests := []struct {
		in      string
		want    []string
		wantErr string
	}{
		{in: "a", want: []string{"a"}},
		{in: "A", want: []string{"shift", "a"}},
		{in: "-", want: []string{"minus"}},
		{in: "ctrl-a", want: []string{"ctrl", "a"}},
		{in: "CTRL-a", want: []string{"ctrl", "a"}},
		{in: "control-c", want: []string{"ctrl", "c"}},
		{in: "ctrl-C", want: []string{"ctrl", "shift", "c"}},
		{in: "shift-A", want: []string{"shift", "a"}},
		{in: "shift-tab", want: []string{"shift", "tab"}},
		{in: "ctrl-alt-delete", want: []string{"ctrl", "alt", "delete"}},
		{in: "ctrl-alt-del", want: []string{"ctrl", "alt", "delete"}},
		{in: "meta-l", want: []string{"meta_l", "l"}},
		{in: "super-r", want: []string{"meta_l", "r"}},
		{in: "alt-f4", want: []string{"alt", "f4"}},
		{in: "ctrl--", want: []string{"ctrl", "minus"}},
		{in: "ctrl-shift-shift-a", want: []string{"ctrl", "shift", "a"}},
		{in: "ret", want: []string{"ret"}},
		{in: "enter", want: []string{"ret"}},
		{in: "Return", want: []string{"ret"}},
		{in: "esc", want: []string{"esc"}},
		{in: "escape", want: []string{"esc"}},
		{in: "del", want: []string{"delete"}},
		{in: "pageup", want: []string{"pgup"}},
		{in: "pgup", want: []string{"pgup"}},
		{in: "pagedown", want: []string{"pgdn"}},
		{in: "pgdn", want: []string{"pgdn"}},
		{in: "bksp", want: []string{"backspace"}},
		{in: "space", want: []string{"spc"}},
		{in: "up", want: []string{"up"}},
		{in: "f1", want: []string{"f1"}},
		{in: "F12", want: []string{"f12"}},
		{in: "kp_enter", want: []string{"kp_enter"}},
		{in: "shift_r", want: []string{"shift_r"}},
		{in: "ctrl", want: []string{"ctrl"}},
		{in: "", wantErr: "empty key"},
		{in: "ctrl-", wantErr: "empty key"},
		{in: "ctrl--a", wantErr: "empty key"},
		{in: "hyper-a", wantErr: `unknown modifier "hyper"`},
		{in: "ctrl-bogus", wantErr: `unknown key "bogus"`},
		{in: "f25", wantErr: `unknown key "f25"`},
		{in: "ctrl-é", wantErr: `unknown key "é"`},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseKey(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseKeyEmptyIsSentinel(t *testing.T) {
	for _, in := range []string{"", "ctrl-", "alt--x"} {
		if _, err := ParseKey(in); !errors.Is(err, ErrEmptyKey) {
			t.Errorf("ParseKey(%q) error = %v, want ErrEmptyKey", in, err)
		}
	}
}

func TestParseKeyFunctionKeys(t *testing.T) {
	for i := 1; i <= 12; i++ {
		name := "f" + string(rune('0'+i%10))
		if i >= 10 {
			name = "f1" + string(rune('0'+i-10))
		}
		got, err := ParseKey(name)
		if err != nil || len(got) != 1 || got[0] != name {
			t.Errorf("ParseKey(%q) = %v, %v", name, got, err)
		}
	}
}
