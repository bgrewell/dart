package nodetypes

import (
	"bytes"
	"fmt"
	"io"

	lxdclient "github.com/canonical/lxd/client"

	"github.com/bgrewell/dart/pkg/ifaces"
)

var (
	_ ifaces.FileReader = &LxdNode{}
	_ ifaces.FileWriter = &LxdNode{}
)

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

// modifyPermissions is the LXD API extension that lets a write set the
// permissions of a file that already exists.
const modifyPermissions = "instances_files_modify_permissions"

// WriteFile writes data to path in the instance through LXD's file API,
// created or overwritten, owned by root, as commands run, with mode as its
// permissions. A server without the instances_files_modify_permissions
// extension keeps an existing file's permissions. On a VM the API is
// served by the LXD agent, as exec is.
func (d *LxdNode) WriteFile(path string, data []byte, mode uint32) error {
	if d.client == nil {
		return fmt.Errorf("lxd client not initialized")
	}
	name := d.instanceName()
	args := lxdclient.InstanceFileArgs{
		Content:   bytes.NewReader(data),
		Mode:      int(mode & 0o7777),
		Type:      "file",
		WriteMode: "overwrite",
	}
	if d.client.HasExtension(modifyPermissions) {
		args.ModeModifyExisting = true
	}
	if err := d.client.CreateInstanceFile(name, path, args); err != nil {
		return fmt.Errorf("writing %s to instance %s: %w", path, name, err)
	}
	return nil
}
