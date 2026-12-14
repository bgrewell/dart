package artifactid

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidate(t *testing.T) {
	tests := []struct {
		id      string
		wantErr bool
	}{
		{"boot", false},
		{"boot-screen_1.v2", false},
		{"9lives", false},
		{"", true},
		{"-lead", true},
		{".hidden", true},
		{"a..b", true},
		{"a/b", true},
		{"a b", true},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			err := Validate(tt.id)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestSlugifyAndName(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"Install Packages!", "install-packages"},
		{"  --  ", ""},
		{"A1_b2", "a1-b2"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, Slugify(tt.in), tt.in)
	}
	assert.Equal(t, "boot", Name("boot", "vm", false))
	assert.Equal(t, "boot-vm", Name("boot", "vm", true))
}
