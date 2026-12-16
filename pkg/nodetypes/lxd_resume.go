package nodetypes

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/lxd"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/canonical/lxd/shared/api"
)

var (
	_ ifaces.SnapshotLister = &LxdNode{}
	_ ifaces.Resumer        = &LxdNode{}
)

// Snapshots returns the names of the instance's snapshots.
func (d *LxdNode) Snapshots() ([]string, error) {
	if d.client == nil {
		return nil, fmt.Errorf("lxd client not initialized")
	}
	names, err := d.client.GetInstanceSnapshotNames(d.instanceName())
	if err != nil {
		return nil, fmt.Errorf("listing snapshots of instance %s: %w", d.instanceName(), err)
	}
	return names, nil
}

// Resume takes over the instance an earlier run left behind and rolls it
// back to opts.Snapshot, in place of Setup. It never creates an instance, and
// it does not reconcile the instance's config or devices with the suite: the
// snapshot's config is what the instance runs with. The one exception is
// the console's QMP argument in raw.qemu, which is added back when the
// restored config lacks it, because the console cannot work without it.
//
// Snapshots taken after the target are deleted first when every one of
// them is one of the suite's later checkpoints: some storage drivers (zfs)
// cannot restore a snapshot that has newer ones, and those checkpoints
// describe a run that resuming discards. Any other newer snapshot is left
// alone and the resume fails, on every storage driver, so behaviour does
// not depend on the driver.
//
// A running instance is stopped by the restore; if the restore fails it is
// started again. A stopped one is started, and Resume blocks until the
// instance accepts commands, using the node's boot_wait settings without
// the eject_on_poweroff phase: the instance boots from its disk, so it
// never powers off for media to be ejected.
func (d *LxdNode) Resume(opts ifaces.ResumeOptions) error {
	if d.client == nil {
		return fmt.Errorf("lxd client not initialized")
	}
	ctx := context.Background()
	name := d.instanceName()
	note := opts.Note
	if note == nil {
		note = func(string) {}
	}

	// Checked again here, though the run already called ResumeCheck: the
	// instance may have changed since
	later, err := d.resumePlan(ctx, opts)
	if err != nil {
		return err
	}

	for _, snap := range later {
		note("deleting later checkpoint " + snap)
		if err := lxd.DeleteInstanceSnapshot(ctx, d.client, name, snap); err != nil && !lxd.IsNotFound(err) {
			return fmt.Errorf("deleting later checkpoint %s of instance %s: %w", snap, name, err)
		}
	}

	state, _, err := d.client.GetInstanceState(name)
	if err != nil {
		return fmt.Errorf("getting state of instance %s: %w", name, err)
	}
	wasRunning := state.Status != "Stopped"

	if err := lxd.RestoreInstanceSnapshot(ctx, d.client, name, opts.Snapshot, opts.Stateful); err != nil {
		// A failed restore can leave a running instance stopped
		if wasRunning {
			if startErr := d.startIfStopped(); startErr != nil {
				return fmt.Errorf("%w (starting the instance again also failed: %v)", err, startErr)
			}
		}
		return err
	}

	if d.console != nil {
		if err := d.restoreConsoleArg(); err != nil {
			return err
		}
	}

	if err := d.startIfStopped(); err != nil {
		return fmt.Errorf("starting instance %s after restoring snapshot %s: %w", name, opts.Snapshot, err)
	}

	if err := d.waitForReady(false); err != nil {
		return fmt.Errorf("instance %s did not become ready after restoring snapshot %s: %w", name, opts.Snapshot, err)
	}
	return nil
}

// ResumeCheck makes Resume's checks without changing anything: the
// instance exists in the node's project, the snapshot exists, every newer
// snapshot is one of the suite's later checkpoints, and the host can serve
// the console when it is on.
func (d *LxdNode) ResumeCheck(opts ifaces.ResumeOptions) error {
	if d.client == nil {
		return fmt.Errorf("lxd client not initialized")
	}
	_, err := d.resumePlan(context.Background(), opts)
	return err
}

// resumePlan makes the read-only checks for a resume and returns the later
// checkpoints to delete before the restore.
func (d *LxdNode) resumePlan(ctx context.Context, opts ifaces.ResumeOptions) ([]string, error) {
	name := d.instanceName()
	if _, _, err := d.client.GetInstance(name); err != nil {
		if lxd.IsNotFound(err) {
			return nil, fmt.Errorf("instance %q not found in project %q: run once without --resume (with --cleanup none) to create it",
				name, d.options.Project)
		}
		return nil, fmt.Errorf("looking up instance %q in project %q: %w", name, d.options.Project, err)
	}

	later, err := d.snapshotsToDiscard(opts)
	if err != nil {
		return nil, err
	}

	// The console needs host access, which is checked before anything
	// changes, as Setup does
	if d.console != nil {
		if err := d.console.preflight(ctx, d.name); err != nil {
			return nil, err
		}
	}
	return later, nil
}

// snapshotsToDiscard checks the target snapshot exists and returns the
// snapshots newer than it, oldest first, which must all be later
// checkpoints. Anything else newer is an error naming it.
func (d *LxdNode) snapshotsToDiscard(opts ifaces.ResumeOptions) ([]string, error) {
	name := d.instanceName()
	snapshots, err := d.client.GetInstanceSnapshots(name)
	if err != nil {
		return nil, fmt.Errorf("listing snapshots of instance %s: %w", name, err)
	}
	var target *api.InstanceSnapshot
	names := make([]string, 0, len(snapshots))
	for i := range snapshots {
		names = append(names, snapshots[i].Name)
		if snapshots[i].Name == opts.Snapshot {
			target = &snapshots[i]
		}
	}
	if target == nil {
		have := "it has no snapshots"
		if len(names) > 0 {
			sort.Strings(names)
			have = "its snapshots are " + strings.Join(names, ", ")
		}
		return nil, fmt.Errorf("instance %q in project %q has no snapshot %q (%s): run once without --resume (with --cleanup none) to create it",
			name, d.options.Project, opts.Snapshot, have)
	}

	newer := make([]api.InstanceSnapshot, 0, len(snapshots))
	for _, snap := range snapshots {
		if snap.CreatedAt.After(target.CreatedAt) {
			newer = append(newer, snap)
		}
	}
	sort.Slice(newer, func(i, j int) bool { return newer[i].CreatedAt.Before(newer[j].CreatedAt) })

	var later, foreign []string
	for _, snap := range newer {
		if slices.Contains(opts.LaterCheckpoints, snap.Name) {
			later = append(later, snap.Name)
		} else {
			foreign = append(foreign, snap.Name)
		}
	}
	if len(foreign) > 0 {
		owner := opts.Owner
		if owner == "" {
			owner = "suite"
		}
		return nil, fmt.Errorf("instance %q has snapshot(s) taken after %q that are not later checkpoints of this %s: %s. "+
			"Some storage drivers (zfs) cannot restore a snapshot that has newer ones, and DART never deletes snapshots it did not take: "+
			"delete them (lxc delete %s/<snapshot>), or resume from a later checkpoint",
			name, opts.Snapshot, owner, strings.Join(foreign, ", "), name)
	}
	return later, nil
}

// startIfStopped starts the instance when it is stopped.
func (d *LxdNode) startIfStopped() error {
	state, _, err := d.client.GetInstanceState(d.instanceName())
	if err != nil {
		return fmt.Errorf("getting state of instance %s: %w", d.instanceName(), err)
	}
	if state.Status != "Stopped" {
		return nil
	}
	return d.setState(api.InstanceStatePut{Action: "start", Timeout: -1})
}

// restoreConsoleArg adds the console's QMP argument to raw.qemu when the
// restored config lacks it, as a snapshot taken without the console does.
// LXD only accepts a raw.qemu change on a stopped instance, so a running
// one is stopped first; Resume starts it again. That loses the memory a
// stateful restore brought back, which cannot be helped: QEMU reads its
// arguments only when it starts.
func (d *LxdNode) restoreConsoleArg() error {
	name := d.instanceName()
	inst, _, err := d.client.GetInstance(name)
	if err != nil {
		return fmt.Errorf("getting instance %s to check its console: %w", name, err)
	}
	existing := inst.Config["raw.qemu"]
	merged := mergeRawQemu(existing, d.console.rawQemuArg())
	if merged == strings.TrimSpace(existing) {
		return nil
	}

	state, _, err := d.client.GetInstanceState(name)
	if err != nil {
		return fmt.Errorf("getting state of instance %s: %w", name, err)
	}
	if state.Status != "Stopped" {
		if err := d.setState(api.InstanceStatePut{Action: "stop", Timeout: -1, Force: true}); err != nil {
			return fmt.Errorf("stopping instance %s to add the console to raw.qemu: %w", name, err)
		}
	}

	// Re-read after the stop so the update carries the current etag
	inst, etag, err := d.client.GetInstance(name)
	if err != nil {
		return fmt.Errorf("getting instance %s to add the console to raw.qemu: %w", name, err)
	}
	put := inst.Writable()
	if put.Config == nil {
		put.Config = map[string]string{}
	}
	put.Config["raw.qemu"] = mergeRawQemu(put.Config["raw.qemu"], d.console.rawQemuArg())
	op, err := d.client.UpdateInstance(name, put, etag)
	if err == nil {
		err = op.Wait()
	}
	if err != nil {
		return fmt.Errorf("adding the console to raw.qemu of instance %s: %w", name, err)
	}
	return nil
}

// setState changes the instance's state and waits for the change.
func (d *LxdNode) setState(req api.InstanceStatePut) error {
	op, err := d.client.UpdateInstanceState(d.instanceName(), req, "")
	if err != nil {
		return err
	}
	return op.Wait()
}
