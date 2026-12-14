package console

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// eventLog records key events and sleeps in one ordered stream, so a test
// can assert the exact schedule: "+a" presses a, "-a" releases it, and
// "sleep 50ms" is a pause.
type eventLog struct {
	entries []string
	// failOn makes the KeyEvents call with this rendering fail, e.g. "+a".
	failOn string
	// cancelOnSleep cancels the context at the given sleep (1-based).
	cancelOnSleep int
	cancel        context.CancelFunc
	sleeps        int
	ctxAtRelease  []error
}

func render(qcodes []string, down bool) string {
	sign := "-"
	if down {
		sign = "+"
	}
	return sign + strings.Join(qcodes, " "+sign)
}

func (l *eventLog) KeyEvents(ctx context.Context, qcodes []string, down bool) error {
	r := render(qcodes, down)
	l.entries = append(l.entries, r)
	if !down {
		l.ctxAtRelease = append(l.ctxAtRelease, ctx.Err())
	}
	if r == l.failOn {
		return errors.New("qmp gone")
	}
	return nil
}

func (l *eventLog) sleep(ctx context.Context, d time.Duration) error {
	l.sleeps++
	l.entries = append(l.entries, "sleep "+d.String())
	if l.sleeps == l.cancelOnSleep && l.cancel != nil {
		l.cancel()
	}
	return ctx.Err()
}

func TestSendChordsEventSequence(t *testing.T) {
	tests := []struct {
		name     string
		chords   [][]string
		keyDelay time.Duration
		hold     time.Duration
		want     []string
	}{
		{
			name:   "plain key",
			chords: [][]string{{"a"}},
			hold:   50 * time.Millisecond,
			want:   []string{"+a", "sleep 50ms", "-a"},
		},
		{
			name:   "shift chord releases in reverse",
			chords: [][]string{{"shift", "a"}},
			hold:   20 * time.Millisecond,
			want:   []string{"+shift +a", "sleep 20ms", "-a -shift"},
		},
		{
			name:   "ctrl-alt-delete",
			chords: [][]string{{"ctrl", "alt", "delete"}},
			hold:   100 * time.Millisecond,
			want:   []string{"+ctrl +alt +delete", "sleep 100ms", "-delete -alt -ctrl"},
		},
		{
			name:   "default hold",
			chords: [][]string{{"ret"}},
			want:   []string{"+ret", "sleep 50ms", "-ret"},
		},
		{
			name:     "key delay between chords only",
			chords:   [][]string{{"h"}, {"i"}, {"ret"}},
			keyDelay: 30 * time.Millisecond,
			hold:     10 * time.Millisecond,
			want: []string{
				"+h", "sleep 10ms", "-h",
				"sleep 30ms",
				"+i", "sleep 10ms", "-i",
				"sleep 30ms",
				"+ret", "sleep 10ms", "-ret",
			},
		},
		{
			name:   "no delay sends back to back",
			chords: [][]string{{"a"}, {"b"}},
			hold:   10 * time.Millisecond,
			want:   []string{"+a", "sleep 10ms", "-a", "+b", "sleep 10ms", "-b"},
		},
		{
			name: "empty",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &eventLog{}
			if err := sendChords(context.Background(), l, tt.chords, tt.keyDelay, tt.hold, l.sleep); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(l.entries, tt.want) {
				t.Errorf("events =\n%q\nwant\n%q", l.entries, tt.want)
			}
		})
	}
}

func TestSendChordsTypeStringOrder(t *testing.T) {
	chords, err := TypeString("Hi")
	if err != nil {
		t.Fatal(err)
	}
	l := &eventLog{}
	if err := sendChords(context.Background(), l, chords, 0, 10*time.Millisecond, l.sleep); err != nil {
		t.Fatal(err)
	}
	want := []string{"+shift +h", "sleep 10ms", "-h -shift", "+i", "sleep 10ms", "-i"}
	if !reflect.DeepEqual(l.entries, want) {
		t.Errorf("events = %q, want %q", l.entries, want)
	}
}

func TestSendChordsAlwaysReleases(t *testing.T) {
	t.Run("press fails", func(t *testing.T) {
		l := &eventLog{failOn: "+ctrl +c"}
		err := sendChords(context.Background(), l, [][]string{{"a"}, {"ctrl", "c"}, {"b"}}, 0, 10*time.Millisecond, l.sleep)
		if err == nil || !strings.Contains(err.Error(), "chord 1 (ctrl+c)") || !strings.Contains(err.Error(), "qmp gone") {
			t.Fatalf("err = %v", err)
		}
		want := []string{"+a", "sleep 10ms", "-a", "+ctrl +c", "-c -ctrl"}
		if !reflect.DeepEqual(l.entries, want) {
			t.Errorf("events = %q, want %q", l.entries, want)
		}
	})
	t.Run("release fails", func(t *testing.T) {
		l := &eventLog{failOn: "-a"}
		err := sendChords(context.Background(), l, [][]string{{"a"}, {"b"}}, 0, 10*time.Millisecond, l.sleep)
		if err == nil || !strings.Contains(err.Error(), "chord 0 (a)") {
			t.Fatalf("err = %v", err)
		}
		if len(l.entries) != 3 {
			t.Errorf("events = %q, want stop after the failed release", l.entries)
		}
	})
	t.Run("cancelled during hold", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		l := &eventLog{cancelOnSleep: 1, cancel: cancel}
		err := sendChords(ctx, l, [][]string{{"shift", "x"}, {"y"}}, 0, 10*time.Millisecond, l.sleep)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		want := []string{"+shift +x", "sleep 10ms", "-x -shift"}
		if !reflect.DeepEqual(l.entries, want) {
			t.Errorf("events = %q, want %q", l.entries, want)
		}
		// The release must go out on a live context, or a real client
		// would refuse to send it
		if l.ctxAtRelease[0] != nil {
			t.Errorf("release sent on an ended context: %v", l.ctxAtRelease[0])
		}
	})
	t.Run("cancelled during key delay", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		l := &eventLog{cancelOnSleep: 2, cancel: cancel}
		err := sendChords(ctx, l, [][]string{{"a"}, {"b"}}, time.Second, 10*time.Millisecond, l.sleep)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		want := []string{"+a", "sleep 10ms", "-a", "sleep 1s"}
		if !reflect.DeepEqual(l.entries, want) {
			t.Errorf("events = %q, want %q", l.entries, want)
		}
	})
	t.Run("already cancelled sends nothing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		l := &eventLog{}
		if err := sendChords(ctx, l, [][]string{{"a"}}, 0, 0, l.sleep); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if len(l.entries) != 0 {
			t.Errorf("events = %q", l.entries)
		}
	})
}

// The real sleep keeps each key down for at least the hold time and spaces
// chords at least keyDelay apart.
func TestSendChordsRealTiming(t *testing.T) {
	type stamped struct {
		at   time.Time
		what string
	}
	var log []stamped
	ks := keyEventFunc(func(_ context.Context, q []string, down bool) error {
		log = append(log, stamped{time.Now(), render(q, down)})
		return nil
	})
	hold, delay := 15*time.Millisecond, 25*time.Millisecond
	if err := SendChords(context.Background(), ks, [][]string{{"a"}, {"b"}}, delay, hold); err != nil {
		t.Fatal(err)
	}
	if len(log) != 4 {
		t.Fatalf("log = %v", log)
	}
	for _, pair := range [][2]int{{0, 1}, {2, 3}} {
		if held := log[pair[1]].at.Sub(log[pair[0]].at); held < hold {
			t.Errorf("%s held %v, want >= %v", log[pair[0]].what, held, hold)
		}
	}
	if gap := log[2].at.Sub(log[1].at); gap < delay {
		t.Errorf("gap between chords %v, want >= %v", gap, delay)
	}
}

type keyEventFunc func(ctx context.Context, q []string, down bool) error

func (f keyEventFunc) KeyEvents(ctx context.Context, q []string, down bool) error {
	return f(ctx, q, down)
}

func TestClientImplementsKeyEventSender(t *testing.T) {
	var _ KeyEventSender = (*Client)(nil)
}
