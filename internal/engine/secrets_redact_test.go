package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSecretsRedactAll(t *testing.T) {
	r := &Redactor{}
	s := &Secrets{File: map[string]string{"a": "file-one", "b": "", "c": "file-two"}}
	s.RedactAll(r, []string{"DART_SECRET_X=env-one", "HOME=/home/x", "DART_SECRETX=not-a-secret", "DART_SECRET_EMPTY=", "DART_SECRET_EQ=a=b", "BROKEN"})
	assert.Equal(t, "*** *** *** /home/x not-a-secret ***", r.String("file-one file-two env-one /home/x not-a-secret a=b"))

	var none *Redactor
	s.RedactAll(none, []string{"DART_SECRET_X=v"}) // a nil redactor is a no-op
}
