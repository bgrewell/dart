package console

import (
	"reflect"
	"strings"
	"testing"
)

// vcsaBuf builds a vcsa buffer from rows of bytes, padded with spaces.
func vcsaBuf(cols, x, y int, rows ...string) []byte {
	b := []byte{byte(len(rows)), byte(cols), byte(x), byte(y)}
	for _, r := range rows {
		for i := range cols {
			c := byte(' ')
			if i < len(r) {
				c = r[i]
			}
			b = append(b, c, 0x07)
		}
	}
	return b
}

func TestCP437Table(t *testing.T) {
	if len(cp437) != 256 {
		t.Fatalf("cp437 has %d entries, want 256", len(cp437))
	}
	for b := 0x20; b < 0x7f; b++ {
		if cp437[b] != rune(b) {
			t.Errorf("cp437[%#x] = %q, want ASCII", b, cp437[b])
		}
	}
	spot := map[byte]rune{0x00: ' ', 0x01: '☺', 0x7f: '⌂', 0x80: 'Ç', 0xb3: '│', 0xc4: '─', 0xc9: '╔', 0xbb: '╗', 0xc8: '╚', 0xbc: '╝', 0xcd: '═', 0xba: '║', 0xdb: '█', 0xe1: 'ß', 0xfe: '■', 0xff: ' '}
	for b, want := range spot {
		if cp437[b] != want {
			t.Errorf("cp437[%#x] = %q, want %q", b, cp437[b], want)
		}
	}
}

func TestParseVCSA(t *testing.T) {
	box := string([]byte{0xc9, 0xcd, 0xbb})
	tests := []struct {
		name      string
		in        []byte
		wantLines []string
		wantX     int
		wantY     int
		wantErr   string
	}{
		{
			name:      "simple",
			in:        vcsaBuf(10, 3, 1, "login:", "", "x"),
			wantLines: []string{"login:", "", "x"},
			wantX:     3, wantY: 1,
		},
		{
			name:      "box drawing",
			in:        vcsaBuf(4, 0, 0, box+" "),
			wantLines: []string{"╔═╗"},
		},
		{
			name:      "trailing bytes ignored",
			in:        append(vcsaBuf(2, 0, 0, "ab"), 'z', 'z'),
			wantLines: []string{"ab"},
		},
		{
			name:      "nul is blank",
			in:        []byte{1, 3, 0, 0, 'a', 7, 0, 7, 0, 7},
			wantLines: []string{"a"},
		},
		{
			name:      "leading spaces kept",
			in:        vcsaBuf(5, 0, 0, "  hi"),
			wantLines: []string{"  hi"},
		},
		{name: "empty", in: nil, wantErr: "shorter than"},
		{name: "short header", in: []byte{1, 2}, wantErr: "shorter than"},
		{name: "zero rows", in: []byte{0, 80, 0, 0}, wantErr: "invalid dimensions"},
		{name: "zero cols", in: []byte{25, 0, 0, 0}, wantErr: "invalid dimensions"},
		{name: "truncated", in: vcsaBuf(4, 0, 0, "ab")[:9], wantErr: "truncated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := ParseVCSA(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Lines(); !reflect.DeepEqual(got, tt.wantLines) {
				t.Errorf("Lines() = %q, want %q", got, tt.wantLines)
			}
			if got, want := s.Text(), strings.Join(tt.wantLines, "\n"); got != want {
				t.Errorf("Text() = %q, want %q", got, want)
			}
			if x, y := s.Cursor(); x != tt.wantX || y != tt.wantY {
				t.Errorf("Cursor() = %d,%d, want %d,%d", x, y, tt.wantX, tt.wantY)
			}
			if s.Rows != len(tt.wantLines) {
				t.Errorf("Rows = %d, want %d", s.Rows, len(tt.wantLines))
			}
		})
	}
}

func TestScreenLinesIsCopy(t *testing.T) {
	s, err := ParseVCSA(vcsaBuf(3, 0, 0, "abc"))
	if err != nil {
		t.Fatal(err)
	}
	s.Lines()[0] = "zzz"
	if s.Lines()[0] != "abc" {
		t.Fatal("Lines() exposed internal slice")
	}
}

// vcsuData encodes rows of runes as UTF-32LE cells, padded with spaces.
func vcsuData(cols int, rows ...string) []byte {
	var b []byte
	for _, r := range rows {
		runes := []rune(r)
		for i := range cols {
			c := ' '
			if i < len(runes) {
				c = runes[i]
			}
			b = append(b, byte(c), byte(c>>8), byte(c>>16), byte(c>>24))
		}
	}
	return b
}

func TestParseVCSU(t *testing.T) {
	tests := []struct {
		name      string
		header    []byte
		data      []byte
		wantLines []string
		wantX     int
		wantY     int
		wantErr   string
	}{
		{
			name:      "ascii",
			header:    []byte{2, 8, 6, 0},
			data:      vcsuData(8, "login:", "x"),
			wantLines: []string{"login:", "x"},
			wantX:     6,
		},
		{
			name:      "unicode box and accents",
			header:    []byte{1, 6, 0, 0},
			data:      vcsuData(6, "╔═╗ é"),
			wantLines: []string{"╔═╗ é"},
		},
		{
			name:      "nul and invalid read as space",
			header:    []byte{1, 3, 0, 0},
			data:      []byte{'a', 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff},
			wantLines: []string{"a"},
		},
		{
			name:      "trailing bytes ignored",
			header:    []byte{1, 1, 0, 0},
			data:      append(vcsuData(1, "z"), 1, 2, 3),
			wantLines: []string{"z"},
		},
		{name: "short header", header: []byte{1, 1}, data: vcsuData(1, "a"), wantErr: "header is 2 bytes"},
		{name: "zero dims", header: []byte{0, 1, 0, 0}, wantErr: "invalid dimensions"},
		{name: "truncated", header: []byte{2, 2, 0, 0}, data: vcsuData(2, "ab"), wantErr: "truncated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := ParseVCSU(tt.header, tt.data)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Lines(); !reflect.DeepEqual(got, tt.wantLines) {
				t.Errorf("Lines() = %q, want %q", got, tt.wantLines)
			}
			if x, y := s.Cursor(); x != tt.wantX || y != tt.wantY {
				t.Errorf("Cursor() = %d,%d, want %d,%d", x, y, tt.wantX, tt.wantY)
			}
		})
	}
}
