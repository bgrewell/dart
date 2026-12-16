package environment

import (
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const digestEnv = `version: 1
kind: environment
id: lab
title: Lab
nodes:
  - name: app
    type: lxd
    options: { image: "ubuntu:noble", limits: { cpu: 2 } }
  - name: db
    type: lxd
    options: { image: "ubuntu:noble" }
`

func parseEnv(t *testing.T, src string) *procedure.Environment {
	t.Helper()
	doc, issues := procedure.Parse("lab.yaml", []byte(src))
	require.Empty(t, issues)
	require.NotNil(t, doc.Environment)
	return doc.Environment
}

func TestNodeDigests(t *testing.T) {
	base, err := NodeDigests(parseEnv(t, digestEnv), []string{"app", "db"})
	require.NoError(t, err)
	require.Len(t, base, 2)
	assert.Contains(t, base["app"].Parts, "options.image")
	assert.Contains(t, base["app"].Parts, "type")
	assert.NotContains(t, base["app"].Parts, "name")
	again, err := NodeDigests(parseEnv(t, strings.Replace(digestEnv, "{ image: \"ubuntu:noble\", limits: { cpu: 2 } }", "{ limits: { cpu: 2 }, image: \"ubuntu:noble\" }", 1)), []string{"app"})
	require.NoError(t, err)
	assert.Equal(t, base["app"].Digest, again["app"].Digest, "the order of keys does not matter")

	for _, tc := range []struct {
		name, old, new, want string
	}{
		{"an option", `limits: { cpu: 2 }`, `limits: { cpu: 4 }`, "changed: options.limits"},
		{"an added option", `limits: { cpu: 2 } }`, `limits: { cpu: 2 }, network: br1 }`, "changed: options.network"},
		{"a removed option and the type", "    type: lxd\n    options: { image: \"ubuntu:noble\", limits: { cpu: 2 } }", "    type: lxd-vm\n    options: { image: \"ubuntu:noble\" }", "changed: options.limits, type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(digestEnv, tc.old, tc.new, 1)
			require.NotEqual(t, digestEnv, src)
			now, err := NodeDigests(parseEnv(t, src), []string{"app", "db"})
			require.NoError(t, err)
			assert.NotEqual(t, base["app"].Digest, now["app"].Digest)
			assert.Equal(t, base["db"].Digest, now["db"].Digest, "the other node is unchanged")
			assert.Equal(t, tc.want, DescribeChange(base["app"], now["app"]))
		})
	}

	_, err = NodeDigests(parseEnv(t, digestEnv), []string{"gone"})
	assert.EqualError(t, err, "environment lab defines no node gone")
	assert.Equal(t, "its definition differs", DescribeChange(base["app"], base["app"]))
}
