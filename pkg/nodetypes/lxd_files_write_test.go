package nodetypes

import (
	"errors"
	"io"
	"testing"

	lxdclient "github.com/canonical/lxd/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeServer records CreateInstanceFile calls.
type writeServer struct {
	lxdclient.InstanceServer
	extensions map[string]bool
	err        error
	instance   string
	path       string
	args       lxdclient.InstanceFileArgs
	content    string
}

func (s *writeServer) HasExtension(name string) bool { return s.extensions[name] }

func (s *writeServer) CreateInstanceFile(instance, path string, args lxdclient.InstanceFileArgs) error {
	s.instance, s.path, s.args = instance, path, args
	data, err := io.ReadAll(args.Content)
	if err != nil {
		return err
	}
	s.content = string(data)
	return s.err
}

func TestLxdNodeWriteFile(t *testing.T) {
	tests := []struct {
		name       string
		server     *writeServer
		modifyPerm bool
		wantErr    string
	}{
		{name: "with the permissions extension", server: &writeServer{extensions: map[string]bool{modifyPermissions: true}}, modifyPerm: true},
		{name: "without it", server: &writeServer{}},
		{name: "api error", server: &writeServer{err: errors.New("no space")}, wantErr: "writing /tmp/d/script to instance vm1: no space"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &LxdNode{name: "vm1", client: tt.server, options: LxdNodeOpts{Project: "p"}}
			err := node.WriteFile("/tmp/d/script", []byte("#!/bin/sh\necho hi\n"), 0o700)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "vm1", tt.server.instance)
			assert.Equal(t, "/tmp/d/script", tt.server.path)
			assert.Equal(t, "#!/bin/sh\necho hi\n", tt.server.content)
			assert.Equal(t, 0o700, tt.server.args.Mode)
			assert.Equal(t, "file", tt.server.args.Type)
			assert.Equal(t, "overwrite", tt.server.args.WriteMode)
			assert.Equal(t, int64(0), tt.server.args.UID)
			assert.Equal(t, tt.modifyPerm, tt.server.args.ModeModifyExisting)
		})
	}
	assert.EqualError(t, (&LxdNode{name: "x"}).WriteFile("/a", nil, 0o600), "lxd client not initialized")
}
