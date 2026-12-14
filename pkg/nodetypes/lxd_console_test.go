package nodetypes

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/console"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstanceDirName(t *testing.T) {
	cases := []struct {
		project, instance, want string
	}{
		{"", "vm1", "vm1"},
		{"default", "vm1", "vm1"},
		{"aether", "vm1", "aether_vm1"},
		{"my-proj", "node-a", "my-proj_node-a"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, instanceDirName(c.project, c.instance), "%s/%s", c.project, c.instance)
	}
}

func TestResolveLxdDir(t *testing.T) {
	cases := []struct {
		name     string
		explicit string
		socket   string
		present  []string
		want     string
	}{
		{"explicit wins", "/custom", incusSocket, []string{lxdSnapDir}, "/custom"},
		{"explicit wins over socket parent", "/custom", "/var/lib/lxd/unix.socket", nil, "/custom"},
		// A unix.socket names its state directory, whatever else exists
		{"snap socket", "", "/var/snap/lxd/common/lxd/unix.socket", []string{lxdSnapDir, lxdNativeDir}, lxdSnapDir},
		{"native socket while snap dir exists", "", "/var/lib/lxd/unix.socket", []string{lxdSnapDir, lxdNativeDir}, lxdNativeDir},
		{"incus socket", "", incusSocket, []string{lxdSnapDir}, incusDir},
		{"custom state dir socket", "", "/srv/lxd/unix.socket", []string{lxdSnapDir}, "/srv/lxd"},
		// Without a usable socket path, the stat-based fallback applies
		{"no socket, native only", "", "", []string{lxdNativeDir}, lxdNativeDir},
		{"no socket, both present", "", "", []string{lxdSnapDir, lxdNativeDir}, lxdSnapDir},
		{"nothing found defaults to snap", "", "", nil, lxdSnapDir},
		{"socket not named unix.socket", "", "/run/custom.socket", []string{lxdNativeDir}, lxdNativeDir},
		{"socket at root", "", "/unix.socket", nil, lxdSnapDir},
		{"lookalike name", "", "/run/my-unix.socket", nil, lxdSnapDir},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			exists := func(p string) bool {
				for _, q := range c.present {
					if p == q {
						return true
					}
				}
				return false
			}
			assert.Equal(t, c.want, resolveLxdDir(c.explicit, c.socket, exists))
		})
	}
}

func TestMergeRawQemu(t *testing.T) {
	const arg = "-qmp unix:/x/qmp-ext.sock,server=on,wait=off"
	cases := []struct {
		name, existing, want string
	}{
		{"unset", "", arg},
		{"whitespace only", "   ", arg},
		{"keeps suite args", "-device virtio-rng-pci", "-device virtio-rng-pci " + arg},
		{"trims", "  -smbios type=1 ", "-smbios type=1 " + arg},
		{"idempotent", "-a " + arg, "-a " + arg},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, mergeRawQemu(c.existing, arg))
		})
	}
}

func testConsole(opts LxdNodeOpts, euid int) *lxdConsole {
	return newLxdConsole(opts, "vm1", "", euid, func(string) bool { return false })
}

func TestBuildInstanceConfig(t *testing.T) {
	on := testConsole(LxdNodeOpts{Project: "proj", Console: &LxdConsoleOpts{QMP: true}}, 0)
	want := "-qmp unix:/var/snap/lxd/common/lxd/logs/proj_vm1/qmp-ext.sock,server=on,wait=off"

	cases := []struct {
		name       string
		configured map[string]interface{}
		console    *lxdConsole
		want       map[string]string
	}{
		{"no console", map[string]interface{}{"limits.cpu": 2}, nil, map[string]string{"limits.cpu": "2"}},
		{"console adds raw.qemu", nil, on, map[string]string{"raw.qemu": want}},
		{"console appends to suite raw.qemu",
			map[string]interface{}{"raw.qemu": "-device foo", "security.secureboot": false}, on,
			map[string]string{"raw.qemu": "-device foo " + want, "security.secureboot": "false"}},
		{"suite raw.qemu untouched without console",
			map[string]interface{}{"raw.qemu": "-device foo"}, nil, map[string]string{"raw.qemu": "-device foo"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, buildInstanceConfig(c.configured, c.console))
		})
	}
}

func TestLxdConsolePaths(t *testing.T) {
	assert.Nil(t, testConsole(LxdNodeOpts{}, 1000), "console off")
	assert.Nil(t, testConsole(LxdNodeOpts{Console: &LxdConsoleOpts{QMP: false}}, 1000), "qmp false")

	c := testConsole(LxdNodeOpts{Project: "aether", Console: &LxdConsoleOpts{QMP: true, LxdDir: "/srv/lxd"}}, 1000)
	require.NotNil(t, c)
	assert.Equal(t, "/srv/lxd/logs/aether_vm1/qmp-ext.sock", c.socketPath())
	assert.Equal(t, "/srv/lxd/devices/aether_vm1/shots", c.shotsDir())
	assert.Equal(t, "lxd", c.qemuUser)
	assert.Equal(t, ConsoleSudoAuto, c.sudo)

	c = testConsole(LxdNodeOpts{Console: &LxdConsoleOpts{QMP: true, QemuUser: "nobody"}}, 0)
	assert.Equal(t, "nobody", c.qemuUser)
	assert.Equal(t, "/var/snap/lxd/common/lxd/logs/vm1/qmp-ext.sock", c.socketPath())
}

func TestLxdConsoleUseSudo(t *testing.T) {
	cases := []struct {
		sudo string
		euid int
		want bool
	}{
		{"", 0, false},
		{"auto", 0, false},
		{"auto", 1000, true},
		{"always", 0, true},
		{"always", 1000, true},
		{"never", 0, false},
		{"never", 1000, false},
	}
	for _, c := range cases {
		lc := testConsole(LxdNodeOpts{Console: &LxdConsoleOpts{QMP: true, Sudo: c.sudo}}, c.euid)
		assert.Equal(t, c.want, lc.useSudo(), "sudo=%q euid=%d", c.sudo, c.euid)
		_, isExec := lc.run.(execRunner)
		assert.True(t, isExec)
		if c.want {
			assert.Equal(t, []string{"sudo", "-n"}, lc.run.(execRunner).prefix)
		} else {
			assert.Empty(t, lc.run.(execRunner).prefix)
		}
	}
}

func TestValidateConsole(t *testing.T) {
	vm := string("virtual-machine")
	cases := []struct {
		name    string
		opts    LxdNodeOpts
		wantErr string
	}{
		{"absent", LxdNodeOpts{InstanceType: "container"}, ""},
		{"vm with qmp", LxdNodeOpts{InstanceType: vm, Console: &LxdConsoleOpts{QMP: true}}, ""},
		{"qmp false on container is fine", LxdNodeOpts{InstanceType: "container", Console: &LxdConsoleOpts{}}, ""},
		{"container", LxdNodeOpts{InstanceType: "container", Console: &LxdConsoleOpts{QMP: true}}, "needs a virtual machine"},
		{"remote", LxdNodeOpts{InstanceType: vm, RemoteAddr: "https://10.0.0.1:8443", Console: &LxdConsoleOpts{QMP: true}}, "local LXD server"},
		{"bad sudo", LxdNodeOpts{InstanceType: vm, Console: &LxdConsoleOpts{QMP: true, Sudo: "sometimes"}}, `console.sudo must be auto, always or never (got "sometimes")`},
		{"bad sudo even when off", LxdNodeOpts{Console: &LxdConsoleOpts{Sudo: "yes"}}, "console.sudo"},
		{"sudo never ok", LxdNodeOpts{InstanceType: vm, Console: &LxdConsoleOpts{QMP: true, Sudo: "never"}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.opts.validateConsole()
			if c.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.wantErr)
		})
	}
}

func TestValidateNodeOptionsConsole(t *testing.T) {
	cases := []struct {
		name     string
		nodeType string
		console  interface{}
		extra    map[string]interface{}
		wantErr  string
	}{
		{"lxd-vm ok", "lxd-vm", map[string]interface{}{"qmp": true, "sudo": "auto", "lxd_dir": "/x", "qemu_user": "lxd"}, nil, ""},
		{"lxd with instance_type ok", "lxd", map[string]interface{}{"qmp": true}, map[string]interface{}{"instance_type": "virtual-machine"}, ""},
		{"lxd container rejected", "lxd", map[string]interface{}{"qmp": true}, nil, "needs a virtual machine"},
		{"typo key", "lxd-vm", map[string]interface{}{"qmp_enabled": true}, nil, `unknown console option "qmp_enabled"`},
		{"not a map", "lxd-vm", true, nil, "console must be a map"},
		{"remote", "lxd-vm", map[string]interface{}{"qmp": true}, map[string]interface{}{"remote_addr": "https://h:8443"}, "local LXD server"},
		{"bad sudo", "lxd-vm", map[string]interface{}{"qmp": true, "sudo": "nope"}, nil, "console.sudo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opts := map[string]interface{}{"image": "ubuntu:24.04", "console": c.console}
			for k, v := range c.extra {
				opts[k] = v
			}
			err := ValidateNodeOptions(&config.NodeConfig{Name: "vm", Type: c.nodeType, Options: opts})
			if c.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.wantErr)
		})
	}
}

// fakeRunner records host commands and answers them from a script.
type fakeRunner struct {
	calls  []string
	answer func(cmd string) ([]byte, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	cmd := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, cmd)
	if f.answer != nil {
		return f.answer(cmd)
	}
	return nil, nil
}

func TestPreflight(t *testing.T) {
	missing := func(string) error { return errors.New("not found") }
	present := func(string) error { return nil }
	cases := []struct {
		name      string
		sudo      string
		euid      int
		answer    func(string) ([]byte, error)
		look      func(string) error
		wantErr   []string
		wantCalls []string
	}{
		{name: "root auto runs nothing", sudo: "auto", euid: 0},
		{name: "root never runs nothing", sudo: "never", euid: 0},
		{name: "non-root never fails", sudo: "never", euid: 1000, wantErr: []string{"console.sudo is never", "not running as root"}},
		{name: "sudo works", sudo: "auto", euid: 1000, wantCalls: []string{"true", "socat -V"}},
		{name: "always as root still checks", sudo: "always", euid: 0, wantCalls: []string{"true", "socat -V"}},
		{
			name: "sudo needs a password", sudo: "auto", euid: 1000,
			answer: func(cmd string) ([]byte, error) {
				return nil, errors.New("sudo: a password is required")
			},
			wantErr:   []string{"`sudo -n true` failed", "a password is required", "socat, install, cat, rm", "NOPASSWD"},
			wantCalls: []string{"true"},
		},
		{
			name: "socat missing", sudo: "auto", euid: 1000, look: missing,
			answer: func(cmd string) ([]byte, error) {
				if cmd == "socat -V" {
					return nil, errors.New("sudo: socat: command not found")
				}
				return nil, nil
			},
			wantErr: []string{"socat is not installed"},
		},
		{
			name: "socat not permitted", sudo: "auto", euid: 1000, look: present,
			answer: func(cmd string) ([]byte, error) {
				if cmd == "socat -V" {
					return nil, errors.New("not allowed")
				}
				return nil, nil
			},
			wantErr: []string{"`sudo -n socat -V` failed", "socat, install, cat, rm"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lc := testConsole(LxdNodeOpts{Console: &LxdConsoleOpts{QMP: true, Sudo: c.sudo}}, c.euid)
			runner := &fakeRunner{answer: c.answer}
			lc.run = runner
			if c.look != nil {
				lc.look = c.look
			}
			err := lc.preflight(context.Background(), "vm1")
			if len(c.wantErr) == 0 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				for _, want := range c.wantErr {
					assert.Contains(t, err.Error(), want)
				}
			}
			if c.wantCalls != nil {
				assert.Equal(t, c.wantCalls, runner.calls)
			} else if len(c.wantErr) == 0 {
				assert.Empty(t, runner.calls)
			}
		})
	}
}

// helperEnv marks the test binary re-executed as a fake QMP server on its
// stdin and stdout, standing in for `sudo -n socat - UNIX-CONNECT:<sock>`.
const helperEnv = "DART_FAKE_QMP_STDIO"

func TestHelperFakeQMPStdio(t *testing.T) {
	if os.Getenv(helperEnv) == "" {
		t.Skip("helper process")
	}
	out := bufio.NewWriter(os.Stdout)
	_, _ = fmt.Fprintln(out, `{"QMP": {"version": {"qemu": {"major": 8, "minor": 2, "micro": 2}, "package": ""}, "capabilities": []}}`)
	_ = out.Flush()
	dec := json.NewDecoder(os.Stdin)
	for {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if err := dec.Decode(&req); err != nil {
			os.Exit(0)
		}
		_, _ = fmt.Fprintf(out, `{"event": "NOISE"}`+"\n"+`{"return": {}, "id": %s}`+"\n", req.ID)
		_ = out.Flush()
	}
}

func helperDialer(extra ...string) processDialer {
	return processDialer{
		grace: 50 * time.Millisecond,
		argv: func(sock string) []string {
			argv := []string{"env", helperEnv + "=1", os.Args[0], "-test.run=^TestHelperFakeQMPStdio$"}
			return append(argv, extra...)
		},
	}
}

func TestProcessDialerSpeaksQMP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := helperDialer().Dial(ctx, "/ignored.sock")
	require.NoError(t, err)
	client, err := console.NewClient(ctx, conn)
	require.NoError(t, err)
	require.NoError(t, client.KeyEvents(ctx, []string{"ret"}, true))
	require.NoError(t, client.Close())

	pc := conn.(*processConn)
	assert.NotNil(t, pc.cmd.ProcessState, "helper process was not reaped")
}

func TestProcessDialerFailures(t *testing.T) {
	cases := []struct {
		name    string
		argv    []string
		wantErr string
	}{
		{"helper reports why", []string{"sh", "-c", "echo 'E connect(5, AF=1 \"/x.sock\"): No such file or directory' >&2; exit 1"}, "No such file or directory"},
		{"helper exits silently", []string{"sh", "-c", "exit 3"}, "exit status 3"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := processDialer{grace: 50 * time.Millisecond, argv: func(string) []string { return c.argv }}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, err := d.Dial(ctx, "/x.sock")
			require.NoError(t, err)
			_, err = console.NewClient(ctx, conn)
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.wantErr)
		})
	}

	_, err := processDialer{argv: func(string) []string { return []string{"/nonexistent/socat"} }}.Dial(context.Background(), "/x")
	assert.Error(t, err)
}

func TestProcessConnCloseEscalates(t *testing.T) {
	// A helper that ignores end of input and SIGTERM must still be reaped
	d := processDialer{grace: 50 * time.Millisecond, argv: func(string) []string {
		return []string{"sh", "-c", `trap "" TERM; while :; do sleep 1; done`}
	}}
	conn, err := d.Dial(context.Background(), "/x")
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		_ = conn.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not reap a helper that ignores SIGTERM")
	}
	assert.NotNil(t, conn.(*processConn).cmd.ProcessState)
	// Close is idempotent
	assert.NoError(t, conn.Close())
}

func TestExecRunner(t *testing.T) {
	out, err := execRunner{}.Run(context.Background(), "echo", "hi")
	require.NoError(t, err)
	assert.Equal(t, "hi\n", string(out))

	_, err = execRunner{prefix: []string{"sh", "-c"}}.Run(context.Background(), "echo oops >&2; exit 2")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "oops")
	assert.Contains(t, err.Error(), "exit status 2")
}

func TestSecurePathLookup(t *testing.T) {
	cases := []struct {
		name    string
		present []string
		want    string
		wantErr bool
	}{
		{"usr bin", []string{"/usr/bin/socat"}, "/usr/bin/socat", false},
		{"earlier dir wins", []string{"/usr/bin/socat", "/usr/local/sbin/socat"}, "/usr/local/sbin/socat", false},
		{"bin only", []string{"/bin/socat"}, "/bin/socat", false},
		{"outside secure_path ignored", []string{"/home/u/bin/socat", "/snap/bin/socat"}, "", true},
		{"missing", nil, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			exists := func(p string) bool { return slices.Contains(c.present, p) }
			got, err := securePathLookup("socat", exists)
			if c.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

func TestSudoersPaths(t *testing.T) {
	exists := func(p string) bool {
		return slices.Contains([]string{"/usr/local/bin/socat", "/usr/bin/install", "/bin/cat", "/usr/bin/rm"}, p)
	}
	assert.Equal(t, "/usr/local/bin/socat, /usr/bin/install, /bin/cat, /usr/bin/rm", sudoersPaths(exists))
	assert.Equal(t, "/usr/bin/socat, /usr/bin/install, /usr/bin/cat, /usr/bin/rm", sudoersPaths(func(string) bool { return false }))
}

func TestLxdNodeConsoleRedactorIsPerNode(t *testing.T) {
	a, b := &LxdNode{}, &LxdNode{}
	require.NotNil(t, a.ConsoleRedactor())
	assert.Same(t, a.ConsoleRedactor(), a.ConsoleRedactor(), "the same redactor for the node's lifetime")
	a.ConsoleRedactor().Add("s3cret")
	assert.True(t, a.ConsoleRedactor().Active())
	assert.False(t, b.ConsoleRedactor().Active(), "nodes do not share values")
}
