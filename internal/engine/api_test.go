package engine

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewAPIBody(t *testing.T) {
	assert.Nil(t, NewAPIBody(nil))
	assert.Equal(t, &APIBody{Text: `{"a":1}`, Size: 7}, NewAPIBody([]byte(`{"a":1}`)))
	assert.Equal(t, &APIBody{Size: 3, Binary: true}, NewAPIBody([]byte{0xff, 0xfe, 0x00}))

	big := bytes.Repeat([]byte("x"), MaxAPIBody+10)
	b := NewAPIBody(big)
	assert.True(t, b.Truncated)
	assert.Equal(t, MaxAPIBody+10, b.Size)
	assert.Len(t, b.Text, MaxAPIBody)

	// A cut through a character drops the character
	split := append(bytes.Repeat([]byte("x"), MaxAPIBody-1), []byte("é and more")...)
	b = NewAPIBody(split)
	require.True(t, b.Truncated)
	assert.True(t, utf8.ValidString(b.Text))
	assert.Equal(t, MaxAPIBody-1, len(b.Text))
	assert.False(t, strings.HasSuffix(b.Text, "\xc3"))

	// A body exactly at the limit is whole
	assert.False(t, NewAPIBody(bytes.Repeat([]byte("y"), MaxAPIBody)).Truncated)
}

func TestAPIHeaders(t *testing.T) {
	h := http.Header{}
	h.Add("Set-Cookie", "a=1; Path=/")
	h.Add("Set-Cookie", "b=2")
	h.Set("Authorization", "Bearer x")
	h.Set("Accept", "application/json")
	assert.Equal(t, map[string][]string{
		"Accept":        {"application/json"},
		"Authorization": {"***"},
		"Set-Cookie":    {"a=***; Path=/", "b=***"},
	}, APIHeaders(h))
}
