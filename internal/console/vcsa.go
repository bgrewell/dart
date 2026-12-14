package console

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf8"
)

// vcsaHeaderLen is the size of the /dev/vcsa header: rows, cols, cursor x,
// cursor y, one byte each.
const vcsaHeaderLen = 4

// cp437 maps each code page 437 byte to Unicode. Byte 0x00 maps to a space,
// as the console draws it blank.
var cp437 = []rune(" ☺☻♥♦♣♠•◘○◙♂♀♪♫☼►◄↕‼¶§▬↨↑↓→←∟↔▲▼" +
	" !\"#$%&'()*+,-./0123456789:;<=>?" +
	"@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_" +
	"`abcdefghijklmnopqrstuvwxyz{|}~⌂" +
	"ÇüéâäàåçêëèïîìÄÅÉæÆôöòûùÿÖÜ¢£¥₧ƒ" +
	"áíóúñÑªº¿⌐¬½¼¡«»░▒▓│┤╡╢╖╕╣║╗╝╜╛┐" +
	"└┴┬├─┼╞╟╚╔╩╦╠═╬╧╨╤╥╙╘╒╓╫╪┘┌█▄▌▐▀" +
	"αßΓπΣσµτΦΘΩδ∞φε∩≡±≥≤⌠⌡÷≈°∙·√ⁿ²■ ")

// Screen is a decoded snapshot of a Linux virtual console.
type Screen struct {
	// Rows and Cols are the console dimensions.
	Rows, Cols int
	// CursorX and CursorY are the zero-based cursor column and row.
	CursorX, CursorY int

	lines []string
}

// ParseVCSA decodes the contents of /dev/vcsaN: a 4-byte header of rows,
// columns, cursor x and cursor y, followed by rows*cols character/attribute
// byte pairs. Characters are decoded as code page 437 and attributes are
// ignored. Bytes past the last cell are ignored.
func ParseVCSA(b []byte) (Screen, error) {
	if len(b) < vcsaHeaderLen {
		return Screen{}, fmt.Errorf("console: vcsa: %d bytes is shorter than the %d-byte header", len(b), vcsaHeaderLen)
	}
	s := Screen{
		Rows:    int(b[0]),
		Cols:    int(b[1]),
		CursorX: int(b[2]),
		CursorY: int(b[3]),
	}
	if s.Rows == 0 || s.Cols == 0 {
		return Screen{}, fmt.Errorf("console: vcsa: invalid dimensions %dx%d", s.Cols, s.Rows)
	}
	want := vcsaHeaderLen + 2*s.Rows*s.Cols
	if len(b) < want {
		return Screen{}, fmt.Errorf("console: vcsa: truncated: %dx%d screen needs %d bytes, got %d", s.Cols, s.Rows, want, len(b))
	}

	cells := b[vcsaHeaderLen:]
	s.lines = make([]string, s.Rows)
	row := make([]rune, s.Cols)
	for y := range s.Rows {
		for x := range s.Cols {
			row[x] = cp437[cells[2*(y*s.Cols+x)]]
		}
		s.lines[y] = strings.TrimRight(string(row), " ")
	}
	return s, nil
}

// ParseVCSU decodes a screen from the 4-byte /dev/vcsaN header (rows,
// columns, cursor x, cursor y) and the contents of /dev/vcsuN: one
// little-endian UTF-32 code point per cell, already translated by the kernel
// through the console's unicode map, so text is correct whatever font the
// guest uses. NUL and invalid code points read as spaces. Bytes past the last
// cell are ignored. /dev/vcsu exists on Linux 4.19 and later; use ParseVCSA
// on older kernels.
func ParseVCSU(header, data []byte) (Screen, error) {
	if len(header) < vcsaHeaderLen {
		return Screen{}, fmt.Errorf("console: vcsu: header is %d bytes, want %d", len(header), vcsaHeaderLen)
	}
	s := Screen{
		Rows:    int(header[0]),
		Cols:    int(header[1]),
		CursorX: int(header[2]),
		CursorY: int(header[3]),
	}
	if s.Rows == 0 || s.Cols == 0 {
		return Screen{}, fmt.Errorf("console: vcsu: invalid dimensions %dx%d", s.Cols, s.Rows)
	}
	want := 4 * s.Rows * s.Cols
	if len(data) < want {
		return Screen{}, fmt.Errorf("console: vcsu: truncated: %dx%d screen needs %d bytes, got %d", s.Cols, s.Rows, want, len(data))
	}

	s.lines = make([]string, s.Rows)
	row := make([]rune, s.Cols)
	for y := range s.Rows {
		for x := range s.Cols {
			r := rune(binary.LittleEndian.Uint32(data[4*(y*s.Cols+x):]))
			if r == 0 || !utf8.ValidRune(r) {
				r = ' '
			}
			row[x] = r
		}
		s.lines[y] = strings.TrimRight(string(row), " ")
	}
	return s, nil
}

// Lines returns one string per row with trailing spaces trimmed.
func (s Screen) Lines() []string {
	return append([]string(nil), s.lines...)
}

// Text returns the rows joined with '\n'.
func (s Screen) Text() string {
	return strings.Join(s.lines, "\n")
}

// Cursor returns the zero-based cursor column and row.
func (s Screen) Cursor() (x, y int) {
	return s.CursorX, s.CursorY
}
