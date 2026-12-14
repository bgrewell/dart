package nodetypes

import (
	"fmt"
	"io"

	"github.com/bgrewell/dart/pkg/ifaces"
)

var _ ifaces.FileReader = &LxdNode{}

// ReadFile streams a regular file from the instance through LXD's file
// API, so large files never pass through a command's output. On a VM the
// API is served by the LXD agent, as exec is.
func (d *LxdNode) ReadFile(path string) (io.ReadCloser, error) {
	if d.client == nil {
		return nil, fmt.Errorf("lxd client not initialized")
	}
	name := d.instanceName()
	reader, resp, err := d.client.GetInstanceFile(name, path)
	if err != nil {
		return nil, fmt.Errorf("reading %s from instance %s: %w", path, name, err)
	}
	if resp != nil && resp.Type != "" && resp.Type != "file" {
		if reader != nil {
			_ = reader.Close() // nothing was read; the type error is the one to report
		}
		return nil, fmt.Errorf("reading %s from instance %s: it is a %s, not a file", path, name, resp.Type)
	}
	if reader == nil {
		return nil, fmt.Errorf("reading %s from instance %s: no content returned", path, name)
	}
	return reader, nil
}
