package console

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
)

func TestParseActionsValid(t *testing.T) {
	items := []interface{}{
		map[string]interface{}{"wait_for_text": "login:", "timeout": 300},
		map[string]interface{}{"wait_for_regex": `\$ $`, "timeout": 1.5},
		map[string]interface{}{"assert_text": "ubuntu"},
		map[string]interface{}{"assert_regex": "v[0-9]+"},
		map[string]interface{}{"keys": []interface{}{"ctrl-alt-delete", "ret"}},
		map[string]interface{}{"type": "ubuntu\n"},
		map[string]interface{}{"type": "hunter2", "sensitive": true},
		map[string]interface{}{"type": "x", "sensitive": false},
		map[string]interface{}{"screenshot": "login-screen"},
		map[string]interface{}{"sleep": 2},
	}
	got, err := ParseActions(items)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		kind    ActionKind
		desc    string
		check   bool
		timeout time.Duration
	}{
		{WaitForText, `wait for text "login:"`, true, 300 * time.Second},
		{WaitForRegex, `wait for regex "\\$ $"`, true, 1500 * time.Millisecond},
		{AssertText, `assert text "ubuntu"`, true, 0},
		{AssertRegex, `assert regex "v[0-9]+"`, true, 0},
		{Keys, "keys ctrl-alt-delete, ret", false, 0},
		{Type, `type "ubuntu\n"`, false, 0},
		{Type, "type (sensitive)", false, 0},
		{Type, `type "x"`, false, 0},
		{Screenshot, "screenshot login-screen", false, 0},
		{Sleep, "sleep 2s", false, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d actions", len(got))
	}
	for i, w := range want {
		a := got[i]
		if a.Kind != w.kind || a.Description() != w.desc || a.IsCheck() != w.check || a.Timeout != w.timeout {
			t.Errorf("action %d = %s %q check=%v timeout=%v, want %s %q %v %v",
				i, a.Kind, a.Description(), a.IsCheck(), a.Timeout, w.kind, w.desc, w.check, w.timeout)
		}
	}
	if !reflect.DeepEqual(got[4].Chords, [][]string{{"ctrl", "alt", "delete"}, {"ret"}}) {
		t.Errorf("keys chords = %v", got[4].Chords)
	}
	if len(got[5].Chords) != 7 || !got[6].Sensitive || got[7].Sensitive {
		t.Errorf("type parse: %+v / %+v", got[5], got[6])
	}
	if got[1].Regex == nil || !got[1].Regex.MatchString("ubuntu@vm:~$ ") {
		t.Error("regex not compiled")
	}
}

func TestParseActionsErrors(t *testing.T) {
	m := func(kv ...interface{}) map[string]interface{} {
		out := map[string]interface{}{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	tests := []struct {
		name    string
		items   []interface{}
		wantErr string
	}{
		{"empty list", nil, "at least one action"},
		{"not a map", []interface{}{"keys"}, "entry 1: must be a map"},
		{"no verb", []interface{}{m("wait_text", "x")}, `entry 1: no action found (keys: wait_text`},
		{"two verbs", []interface{}{m("keys", []interface{}{"a"}, "type", "b")}, "entry 1: has more than one action (keys, type)"},
		{"extra key on assert", []interface{}{m("assert_text", "x", "timeout", 3)}, `entry 1: unknown key "timeout": assert_text takes no other keys`},
		{"extra key on wait", []interface{}{m("wait_for_text", "x", "sensitive", true)}, `unknown key "sensitive": wait_for_text accepts timeout`},
		{"index is reported", []interface{}{m("sleep", 1), m("sleep", 1), m("bogus", 1)}, "entry 3:"},
		{"empty wait text", []interface{}{m("wait_for_text", "")}, "wait_for_text must be a non-empty string"},
		{"wait text not string", []interface{}{m("wait_for_text", 5)}, "wait_for_text must be a non-empty string (got int)"},
		{"bad regex", []interface{}{m("assert_regex", "(")}, "assert_regex: invalid regex"},
		{"zero timeout", []interface{}{m("wait_for_text", "x", "timeout", 0)}, "timeout must be positive"},
		{"string timeout", []interface{}{m("wait_for_text", "x", "timeout", "5")}, "timeout must be a number"},
		{"keys not list", []interface{}{m("keys", "ret")}, "keys must be a non-empty list"},
		{"keys empty", []interface{}{m("keys", []interface{}{})}, "keys must be a non-empty list"},
		{"keys entry not string", []interface{}{m("keys", []interface{}{1})}, "keys entry must be a string"},
		{"unknown key name", []interface{}{m("keys", []interface{}{"ctrl-bogus"})}, `unknown key "bogus"`},
		{"type empty", []interface{}{m("type", "")}, "type must be a non-empty string"},
		{"type unmappable", []interface{}{m("type", "é")}, `cannot type character 'é'`},
		{"sensitive not bool", []interface{}{m("type", "x", "sensitive", "yes")}, "sensitive must be a boolean"},
		{"screenshot bad id", []interface{}{m("screenshot", "../x")}, "invalid artifact id"},
		{"screenshot empty", []interface{}{m("screenshot", "")}, "screenshot must be a non-empty string"},
		{"sleep negative", []interface{}{m("sleep", -1)}, "sleep must be positive"},
		{"sleep string", []interface{}{m("sleep", "2s")}, "sleep must be a number"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseActions(tt.items)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseActionsSensitiveErrorHidesText(t *testing.T) {
	_, err := ParseActions([]interface{}{map[string]interface{}{"type": "pässword", "sensitive": true}})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "ä") || strings.Contains(err.Error(), "pässword") {
		t.Fatalf("error leaks sensitive text: %v", err)
	}
}

// fakeSession scripts screen reads and records everything sent.
type fakeSession struct {
	mu      sync.Mutex
	screens []fakeRead // consumed in order; the last one repeats
	reads   int
	sent    [][][]string
	sendErr error
	shot    []byte
	shotErr error
	vts     []int
}

type fakeRead struct {
	text string
	err  error
}

func (f *fakeSession) SendChords(_ context.Context, chords [][]string, _, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, chords)
	return f.sendErr
}

func (f *fakeSession) ReadScreen(_ context.Context, vt int) (Screen, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vts = append(f.vts, vt)
	r := f.screens[min(f.reads, len(f.screens)-1)]
	f.reads++
	if r.err != nil {
		return Screen{}, r.err
	}
	return Screen{Rows: 1, Cols: 80, lines: strings.Split(r.text, "\n")}, nil
}

func (f *fakeSession) Screenshot(context.Context) ([]byte, error) {
	return f.shot, f.shotErr
}

type memStore struct {
	saved map[string][]byte
	err   error
}

func (m *memStore) Save(id, ext string, data []byte) (string, error) {
	if m.err != nil {
		return "", m.err
	}
	if m.saved == nil {
		m.saved = map[string][]byte{}
	}
	m.saved[id+"."+ext] = data
	return "/art/" + id + "." + ext, nil
}

func (m *memStore) Dir() string { return "/art" }

func mustParse(t *testing.T, items ...map[string]interface{}) []Action {
	t.Helper()
	list := make([]interface{}, len(items))
	for i, it := range items {
		list[i] = it
	}
	a, err := ParseActions(list)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var fastOpts = RunOptions{VT: 1, PollInterval: time.Millisecond, Timeout: 50 * time.Millisecond}

func TestRunWaitSurvivesReadErrors(t *testing.T) {
	// A rebooting guest: the agent is gone for a while, then the prompt
	// appears
	s := &fakeSession{screens: []fakeRead{
		{err: errors.New("agent not running")},
		{err: errors.New("agent not running")},
		{text: "booting..."},
		{text: "vm login:"},
	}}
	actions := mustParse(t, map[string]interface{}{"wait_for_text": "login:"})
	res := Run(context.Background(), s, nil, actions, fastOpts)
	if len(res) != 1 || !res[0].Passed || res[0].Err != nil {
		t.Fatalf("result = %+v", res)
	}
	if s.reads != 4 {
		t.Errorf("reads = %d, want 4", s.reads)
	}
	if res[0].Screen != "vm login:" {
		t.Errorf("Screen = %q", res[0].Screen)
	}
}

func TestRunWaitTimeoutReportsLastScreenAndError(t *testing.T) {
	tests := []struct {
		name     string
		screens  []fakeRead
		contains []string
		absent   []string
	}{
		{
			name:     "screen never matched",
			screens:  []fakeRead{{text: "Ubuntu 24.04\nbooting"}},
			contains: []string{`wait for text "login:": not found within 20ms`, "last screen (vt1):\nUbuntu 24.04\nbooting"},
			absent:   []string{"last read error"},
		},
		{
			name:     "last read failed",
			screens:  []fakeRead{{text: "grub"}, {err: errors.New("exec failed")}},
			contains: []string{"last read error: exec failed", "last screen (vt1):\ngrub"},
		},
		{
			name:     "never read",
			screens:  []fakeRead{{err: errors.New("no agent")}},
			contains: []string{"last read error: no agent", "the screen was never read"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &fakeSession{screens: tt.screens}
			actions := mustParse(t, map[string]interface{}{"wait_for_text": "login:", "timeout": 0.02})
			res := Run(context.Background(), s, nil, actions, fastOpts)
			if len(res) != 1 || res[0].Passed || res[0].Err != nil {
				t.Fatalf("result = %+v", res)
			}
			for _, c := range tt.contains {
				if !strings.Contains(res[0].Detail, c) {
					t.Errorf("Detail missing %q:\n%s", c, res[0].Detail)
				}
			}
			for _, c := range tt.absent {
				if strings.Contains(res[0].Detail, c) {
					t.Errorf("Detail has %q:\n%s", c, res[0].Detail)
				}
			}
		})
	}
}

func TestRunOrderingAndStopOnFailure(t *testing.T) {
	s := &fakeSession{screens: []fakeRead{{text: "vm login:"}}, shot: []byte("PNG")}
	store := &memStore{}
	actions := mustParse(t,
		map[string]interface{}{"wait_for_text": "login:"},
		map[string]interface{}{"type": "ubuntu"},
		map[string]interface{}{"keys": []interface{}{"ret"}},
		map[string]interface{}{"screenshot": "shot"},
		map[string]interface{}{"sleep": 0.001},
		map[string]interface{}{"assert_regex": "^nope$"},
		map[string]interface{}{"keys": []interface{}{"esc"}},
	)
	opts := fastOpts
	opts.ArtifactName = func(id string) string { return id + "-vm1" }
	res := Run(context.Background(), s, store, actions, opts)

	if len(res) != 6 {
		t.Fatalf("ran %d actions, want 6 (stop after the failed assert)", len(res))
	}
	for i, r := range res {
		if r.Index != i+1 {
			t.Errorf("result %d has Index %d", i, r.Index)
		}
		if wantPass := i < 5; r.Passed != wantPass {
			t.Errorf("result %d (%s) Passed = %v", i, r.Description, r.Passed)
		}
	}
	if len(s.sent) != 2 || s.sent[1][0][0] != "ret" {
		t.Errorf("sent = %v", s.sent)
	}
	if string(store.saved["shot-vm1.png"]) != "PNG" || res[3].Artifact != "/art/shot-vm1.png" {
		t.Errorf("screenshot saved = %v, artifact %q", store.saved, res[3].Artifact)
	}
	if !strings.Contains(res[5].Detail, "not on screen") || !strings.Contains(res[5].Detail, "vm login:") {
		t.Errorf("assert detail = %q", res[5].Detail)
	}
	for _, vt := range s.vts {
		if vt != 1 {
			t.Errorf("read vt %d", vt)
		}
	}
}

func TestRunAssertReadErrorFailsCheck(t *testing.T) {
	s := &fakeSession{screens: []fakeRead{{err: errors.New("exec failed")}}}
	res := Run(context.Background(), s, nil, mustParse(t, map[string]interface{}{"assert_text": "x"}), fastOpts)
	if res[0].Passed || res[0].Err != nil || !strings.Contains(res[0].Detail, "reading the screen failed: exec failed") {
		t.Fatalf("result = %+v", res[0])
	}
	if s.reads != 1 {
		t.Errorf("assert read %d times, want 1", s.reads)
	}
}

func TestRunSensitiveRedaction(t *testing.T) {
	const secret = "hunter2"
	s := &fakeSession{sendErr: errors.New("qmp: send-key [h]: chord 0 (" + secret + ")")}
	actions := mustParse(t, map[string]interface{}{"type": secret, "sensitive": true})
	res := Run(context.Background(), s, nil, actions, fastOpts)
	r := res[0]
	if r.Passed || r.Err == nil {
		t.Fatalf("result = %+v", r)
	}
	for _, text := range []string{r.Description, r.Detail, r.Err.Error(), r.Action.Description()} {
		if strings.Contains(text, secret) || strings.Contains(text, "send-key") {
			t.Errorf("sensitive value leaked: %q", text)
		}
	}

	// Cancellation stays recognizable
	s.sendErr = context.DeadlineExceeded
	res = Run(context.Background(), s, nil, actions, fastOpts)
	if !errors.Is(res[0].Err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want DeadlineExceeded", res[0].Err)
	}

	// Non-sensitive errors pass through untouched
	s.sendErr = errors.New("boom")
	res = Run(context.Background(), s, nil, mustParse(t, map[string]interface{}{"type": "plain"}), fastOpts)
	if res[0].Err == nil || res[0].Err.Error() != "boom" {
		t.Errorf("err = %v", res[0].Err)
	}
}

func TestRunActionErrors(t *testing.T) {
	tests := []struct {
		name    string
		session *fakeSession
		store   artifacts.Store
		action  map[string]interface{}
		wantErr string
	}{
		{"keys send error", &fakeSession{sendErr: errors.New("qmp gone")}, nil,
			map[string]interface{}{"keys": []interface{}{"ret"}}, "qmp gone"},
		{"screenshot without store", &fakeSession{}, nil,
			map[string]interface{}{"screenshot": "x"}, "no artifact store"},
		{"screenshot capture error", &fakeSession{shotErr: errors.New("screendump failed")}, &memStore{},
			map[string]interface{}{"screenshot": "x"}, "screenshot x: screendump failed"},
		{"screenshot save error", &fakeSession{shot: []byte("p")}, &memStore{err: artifacts.ErrExists},
			map[string]interface{}{"screenshot": "x"}, "already exists"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := Run(context.Background(), tt.session, tt.store, mustParse(t, tt.action), fastOpts)
			if len(res) != 1 || res[0].Passed || res[0].Err == nil || !strings.Contains(res[0].Err.Error(), tt.wantErr) {
				t.Fatalf("result = %+v, want error containing %q", res, tt.wantErr)
			}
		})
	}
}

func TestRunContextCancelDuringWait(t *testing.T) {
	s := &fakeSession{screens: []fakeRead{{text: "nothing"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	opts := fastOpts
	opts.Timeout = time.Hour
	res := Run(ctx, s, nil, mustParse(t, map[string]interface{}{"wait_for_text": "x"}), opts)
	if !errors.Is(res[0].Err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", res[0].Err)
	}
}
