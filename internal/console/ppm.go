package console

import (
	"bufio"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
)

// maxPPMDimension bounds width and height so a corrupt header cannot make
// DecodePPM allocate an enormous image.
const maxPPMDimension = 1 << 15

// DecodePPM decodes a binary PPM (P6) image with a maxval of at most 255, as
// written by QMP screendump. Comments and any amount of whitespace are
// accepted between header fields. Samples are scaled to 8 bits when maxval
// is below 255. ASCII PPM (P3), 16-bit samples and truncated pixel data are
// rejected.
func DecodePPM(r io.Reader) (image.Image, error) {
	br := bufio.NewReader(r)

	magic := make([]byte, 2)
	if _, err := io.ReadFull(br, magic); err != nil {
		return nil, fmt.Errorf("console: ppm: reading magic: %w", eofToUnexpected(err))
	}
	switch string(magic) {
	case "P6":
	case "P3":
		return nil, errors.New("console: ppm: ASCII PPM (P3) is not supported, only binary P6")
	default:
		return nil, fmt.Errorf("console: ppm: bad magic %q, want P6", magic)
	}

	var fields [3]int
	for i, name := range []string{"width", "height", "maxval"} {
		v, err := readPPMInt(br)
		if err != nil {
			return nil, fmt.Errorf("console: ppm: reading %s: %w", name, err)
		}
		fields[i] = v
	}
	w, h, maxval := fields[0], fields[1], fields[2]
	if w <= 0 || h <= 0 || w > maxPPMDimension || h > maxPPMDimension {
		return nil, fmt.Errorf("console: ppm: invalid dimensions %dx%d", w, h)
	}
	if maxval <= 0 || maxval > 255 {
		return nil, fmt.Errorf("console: ppm: unsupported maxval %d, want 1-255", maxval)
	}
	// Exactly one whitespace byte separates maxval from the pixel data.
	sep, err := br.ReadByte()
	if err != nil {
		return nil, fmt.Errorf("console: ppm: truncated after header: %w", eofToUnexpected(err))
	}
	if !isPPMSpace(sep) {
		return nil, fmt.Errorf("console: ppm: expected whitespace after maxval, got %q", sep)
	}

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	row := make([]byte, 3*w)
	for y := range h {
		if _, err := io.ReadFull(br, row); err != nil {
			return nil, fmt.Errorf("console: ppm: truncated pixel data at row %d of %d: %w", y, h, eofToUnexpected(err))
		}
		dst := img.Pix[y*img.Stride:]
		for x := range w {
			for c := range 3 {
				v := row[3*x+c]
				if maxval != 255 {
					v = byte((int(v)*255 + maxval/2) / maxval)
				}
				dst[4*x+c] = v
			}
			dst[4*x+3] = 0xff
		}
	}
	return img, nil
}

// ConvertPPMToPNG decodes a binary PPM from src and writes it to dst as PNG.
func ConvertPPMToPNG(dst io.Writer, src io.Reader) error {
	img, err := DecodePPM(src)
	if err != nil {
		return err
	}
	if err := png.Encode(dst, img); err != nil {
		return fmt.Errorf("console: encoding png: %w", err)
	}
	return nil
}

// readPPMInt skips whitespace and '#' comments, then reads a decimal number
// terminated by whitespace or a comment.
func readPPMInt(br *bufio.Reader) (int, error) {
	if err := skipPPMSpace(br); err != nil {
		return 0, err
	}
	n, digits := 0, 0
	for {
		b, err := br.ReadByte()
		if err != nil {
			return 0, eofToUnexpected(err)
		}
		if b < '0' || b > '9' {
			if digits == 0 {
				return 0, fmt.Errorf("expected a number, got %q", b)
			}
			if !isPPMSpace(b) && b != '#' {
				return 0, fmt.Errorf("unexpected %q after number", b)
			}
			// Leave the terminator for the next field: it may be the single
			// separator before pixel data.
			if err := br.UnreadByte(); err != nil {
				return 0, err
			}
			return n, nil
		}
		digits++
		n = n*10 + int(b-'0')
		if n > 1<<24 {
			return 0, errors.New("number too large")
		}
	}
}

func skipPPMSpace(br *bufio.Reader) error {
	for {
		b, err := br.ReadByte()
		if err != nil {
			return eofToUnexpected(err)
		}
		switch {
		case isPPMSpace(b):
		case b == '#':
			if _, err := br.ReadBytes('\n'); err != nil {
				return eofToUnexpected(err)
			}
		default:
			return br.UnreadByte()
		}
	}
}

func isPPMSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	}
	return false
}

func eofToUnexpected(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}
