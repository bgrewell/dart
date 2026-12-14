package console

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func ppmBytes(header string, pix []byte) []byte {
	return append([]byte(header), pix...)
}

func TestDecodePPM(t *testing.T) {
	pix2x1 := []byte{255, 0, 0, 0, 128, 255}
	tests := []struct {
		name    string
		in      []byte
		w, h    int
		want    []color.NRGBA
		wantErr string
	}{
		{
			name: "minimal",
			in:   ppmBytes("P6\n2 1\n255\n", pix2x1),
			w:    2, h: 1,
			want: []color.NRGBA{{255, 0, 0, 255}, {0, 128, 255, 255}},
		},
		{
			name: "comments and whitespace",
			in:   ppmBytes("P6 # made by qemu\n#another\n\t2  \r\n 1 # h\n255 ", pix2x1),
			w:    2, h: 1,
			want: []color.NRGBA{{255, 0, 0, 255}, {0, 128, 255, 255}},
		},
		{
			name: "pixel data starting with whitespace byte",
			in:   ppmBytes("P6\n1 1\n255\n", []byte{'\n', ' ', '#'}),
			w:    1, h: 1,
			want: []color.NRGBA{{'\n', ' ', '#', 255}},
		},
		{
			name: "low maxval scales",
			in:   ppmBytes("P6\n1 1\n15\n", []byte{15, 0, 8}),
			w:    1, h: 1,
			want: []color.NRGBA{{255, 0, 136, 255}},
		},
		{name: "empty", in: nil, wantErr: "reading magic"},
		{name: "ascii p3", in: []byte("P3\n1 1\n255\n255 0 0\n"), wantErr: "P3"},
		{name: "bad magic", in: []byte("P5\n1 1\n255\n\x00"), wantErr: "bad magic"},
		{name: "16 bit", in: ppmBytes("P6\n1 1\n65535\n", make([]byte, 6)), wantErr: "maxval 65535"},
		{name: "zero maxval", in: []byte("P6\n1 1\n0\n"), wantErr: "maxval 0"},
		{name: "zero width", in: []byte("P6\n0 1\n255\n"), wantErr: "invalid dimensions"},
		{name: "huge", in: []byte("P6\n100000 1\n255\n"), wantErr: "invalid dimensions"},
		{name: "number overflow", in: []byte("P6\n99999999999999999999 1\n255\n"), wantErr: "too large"},
		{name: "missing height", in: []byte("P6\n2"), wantErr: "reading width"},
		{name: "non numeric", in: []byte("P6\nx 1\n255\n"), wantErr: "reading width"},
		{name: "junk after number", in: []byte("P6\n2x 1\n255\n"), wantErr: "unexpected 'x'"},
		{name: "unterminated comment", in: []byte("P6\n# no newline"), wantErr: "reading width"},
		{name: "no separator", in: []byte("P6\n1 1\n255"), wantErr: "reading maxval"},
		{name: "truncated pixels", in: ppmBytes("P6\n2 2\n255\n", pix2x1), wantErr: "truncated pixel data at row 1"},
		{name: "no pixels", in: []byte("P6\n1 1\n255\n"), wantErr: "truncated pixel data at row 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			img, err := DecodePPM(bytes.NewReader(tt.in))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if b := img.Bounds(); b.Dx() != tt.w || b.Dy() != tt.h {
				t.Fatalf("bounds = %v, want %dx%d", b, tt.w, tt.h)
			}
			for i, want := range tt.want {
				got := color.NRGBAModel.Convert(img.At(i%tt.w, i/tt.w)).(color.NRGBA)
				if got != want {
					t.Errorf("pixel %d = %v, want %v", i, got, want)
				}
			}
		})
	}
}

// encodePPM writes img as P6 for round-trip tests.
func encodePPM(img image.Image) []byte {
	b := img.Bounds()
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "P6\n%d %d\n255\n", b.Dx(), b.Dy())
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			buf.Write([]byte{c.R, c.G, c.B})
		}
	}
	return buf.Bytes()
}

func testImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x * 7), uint8(y * 13), uint8(x ^ y), 255})
		}
	}
	return img
}

func TestPPMRoundTrip(t *testing.T) {
	for _, size := range [][2]int{{1, 1}, {3, 2}, {64, 48}, {640, 1}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			src := testImage(size[0], size[1])
			got, err := DecodePPM(bytes.NewReader(encodePPM(src)))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(encodePPM(got), encodePPM(src)) {
				t.Fatal("round trip changed pixels")
			}
		})
	}
}

func TestConvertPPMToPNG(t *testing.T) {
	src := testImage(5, 4)
	var out bytes.Buffer
	if err := ConvertPPMToPNG(&out, bytes.NewReader(encodePPM(src))); err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(&out)
	if err != nil {
		t.Fatalf("output is not PNG: %v", err)
	}
	if !bytes.Equal(encodePPM(decoded), encodePPM(src)) {
		t.Fatal("PNG pixels differ from source")
	}

	if err := ConvertPPMToPNG(&out, strings.NewReader("P3\n")); err == nil {
		t.Fatal("expected error for P3 input")
	}
}
