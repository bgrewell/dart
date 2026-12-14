package nodetypes

import (
	"errors"
	"io"
	"strings"
	"testing"

	lxdclient "github.com/canonical/lxd/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fileServer serves GetInstanceFile from a canned reply.
type fileServer struct {
	lxdclient.InstanceServer
	content  string
	fileType string
	noBody   bool
	err      error
	asked    []string
}

func (s *fileServer) GetInstanceFile(instance, path string) (io.ReadCloser, *lxdclient.InstanceFileResponse, error) {
	s.asked = append(s.asked, instance+":"+path)
	if s.err != nil {
		return nil, nil, s.err
	}
	var body io.ReadCloser
	if !s.noBody {
		body = io.NopCloser(strings.NewReader(s.content))
	}
	return body, &lxdclient.InstanceFileResponse{Type: s.fileType}, nil
}

func TestLxdNodeReadFile(t *testing.T) {
	tests := []struct {
		name    string
		server  *fileServer
		want    string
		wantErr string
	}{
		{"file", &fileServer{content: "video", fileType: "file"}, "video", ""},
		{"type not reported", &fileServer{content: "x"}, "x", ""},
		{"directory", &fileServer{fileType: "directory", noBody: true}, "", "it is a directory, not a file"},
		{"symlink", &fileServer{content: "target", fileType: "symlink"}, "", "it is a symlink, not a file"},
		{"no body", &fileServer{fileType: "file", noBody: true}, "", "no content returned"},
		{"api error", &fileServer{err: errors.New("not found")}, "", "reading /tmp/a from instance vm1: not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &LxdNode{name: "vm1", client: tt.server, options: LxdNodeOpts{Project: "p"}}
			r, err := node.ReadFile("/tmp/a")
			assert.Equal(t, []string{"vm1:/tmp/a"}, tt.server.asked)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			data, err := io.ReadAll(r)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			assert.Equal(t, tt.want, string(data))
		})
	}

	_, err := (&LxdNode{name: "x"}).ReadFile("/a")
	assert.ErrorContains(t, err, "lxd client not initialized")
}
