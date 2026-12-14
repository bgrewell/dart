package nodetypes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bgrewell/dart/internal/lxd"
)

// Console option values.
const (
	ConsoleSudoAuto   = "auto"
	ConsoleSudoAlways = "always"
	ConsoleSudoNever  = "never"

	defaultQemuUser = "lxd"

	lxdSnapDir   = "/var/snap/lxd/common/lxd"
	lxdNativeDir = "/var/lib/lxd"
	incusDir     = "/var/lib/incus"
	incusSocket  = "/var/lib/incus/unix.socket"

	// qmpSocketName is the extra QMP socket DART asks QEMU to open, next to
	// LXD's own monitor socket in the instance's log directory.
	qmpSocketName = "qmp-ext.sock"
)

// LxdConsoleOpts turns on console access to an LXD virtual machine. DART
// adds a QMP socket to the VM's QEMU through raw.qemu and uses it to send
// keys and take screenshots. The socket and the screenshot files live in
// LXD's root-owned state directory, so a non-root run reaches them through
// passwordless sudo.
type LxdConsoleOpts struct {
	// QMP enables the console.
	QMP bool `yaml:"qmp,omitempty" json:"qmp"`
	// Sudo selects how host-side privileged access works: auto (sudo only
	// when not running as root), always, or never (fail unless root).
	Sudo string `yaml:"sudo,omitempty" json:"sudo"`
	// LxdDir is LXD's state directory on the host. By default it is the
	// directory holding the server's unix.socket (/var/snap/lxd/common/lxd
	// for the snap, /var/lib/lxd for a native install, /var/lib/incus for
	// Incus), falling back to whichever of the LXD directories exists.
	LxdDir string `yaml:"lxd_dir,omitempty" json:"lxd_dir"`
	// QemuUser is the user QEMU runs as, which must be able to write
	// screenshots. Defaults to lxd.
	QemuUser string `yaml:"qemu_user,omitempty" json:"qemu_user"`
}

// enabled reports whether console access is turned on.
func (c *LxdConsoleOpts) enabled() bool {
	return c != nil && c.QMP
}

// validateConsole checks the console options. It must run after the
// instance type is known, so lxd-vm nodes have instance_type set.
func (o LxdNodeOpts) validateConsole() error {
	c := o.Console
	if c == nil {
		return nil
	}
	switch c.Sudo {
	case "", ConsoleSudoAuto, ConsoleSudoAlways, ConsoleSudoNever:
	default:
		return fmt.Errorf("console.sudo must be auto, always or never (got %q)", c.Sudo)
	}
	if !c.QMP {
		return nil
	}
	if o.InstanceType != string(lxd.InstanceTypeVM) {
		return errors.New("console.qmp needs a virtual machine: use type lxd-vm or instance_type: virtual-machine (containers have no QEMU console)")
	}
	if o.RemoteAddr != "" {
		return errors.New("console.qmp works only with a local LXD server: its QMP socket is a file on the LXD host, and remote_addr points elsewhere")
	}
	return nil
}

// instanceDirName is the directory LXD names after an instance under
// logs/ and devices/: <project>_<instance> outside the default project.
func instanceDirName(project, instance string) string {
	if project == "" || project == lxd.DefaultProject {
		return instance
	}
	return project + "_" + instance
}

// resolveLxdDir picks LXD's state directory: an explicit setting wins; a
// socket named unix.socket lives in the state directory, so its parent is
// used (this covers the snap, native and Incus layouts); otherwise the snap
// directory is used unless only a native /var/lib/lxd exists.
func resolveLxdDir(explicit, socket string, exists func(string) bool) string {
	switch {
	case explicit != "":
		return explicit
	case strings.HasSuffix(socket, "/unix.socket") && path.Dir(socket) != "/":
		return path.Dir(socket)
	case socket == incusSocket:
		return incusDir
	case !exists(lxdSnapDir) && exists(lxdNativeDir):
		return lxdNativeDir
	default:
		return lxdSnapDir
	}
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// mergeRawQemu appends arg to the raw.qemu value a suite already sets,
// keeping the suite's arguments.
func mergeRawQemu(existing, arg string) string {
	existing = strings.TrimSpace(existing)
	if existing == "" {
		return arg
	}
	if strings.Contains(" "+existing+" ", " "+arg+" ") {
		return existing
	}
	return existing + " " + arg
}

// lxdConsole is a node's resolved console configuration plus the host
// seams it uses.
type lxdConsole struct {
	lxdDir   string
	instDir  string
	qemuUser string
	sudo     string
	root     bool

	// run executes privileged host commands; dial opens the QMP socket.
	run  hostRunner
	dial qmpDialer
	// look reports whether a command is installed, for the preflight.
	look func(string) error
}

// newLxdConsole resolves console options for an instance. It returns nil
// when the console is off.
func newLxdConsole(opts LxdNodeOpts, instance, socket string, euid int, exists func(string) bool) *lxdConsole {
	if !opts.Console.enabled() {
		return nil
	}
	c := &lxdConsole{
		lxdDir:   resolveLxdDir(opts.Console.LxdDir, socket, exists),
		instDir:  instanceDirName(opts.Project, instance),
		qemuUser: opts.Console.QemuUser,
		sudo:     opts.Console.Sudo,
		root:     euid == 0,
		look:     func(name string) error { _, err := securePathLookup(name, pathExists); return err },
	}
	if c.qemuUser == "" {
		c.qemuUser = defaultQemuUser
	}
	if c.sudo == "" {
		c.sudo = ConsoleSudoAuto
	}
	if c.useSudo() {
		c.run = execRunner{prefix: []string{"sudo", "-n"}}
		c.dial = processDialer{argv: func(sock string) []string {
			return []string{"sudo", "-n", "socat", "-", "UNIX-CONNECT:" + sock}
		}}.Dial
	} else {
		c.run = execRunner{}
		c.dial = unixDial
	}
	return c
}

// useSudo reports whether host access goes through sudo.
func (c *lxdConsole) useSudo() bool {
	return c.sudo == ConsoleSudoAlways || (c.sudo == ConsoleSudoAuto && !c.root)
}

// socketPath is the extra QMP socket's path on the host.
func (c *lxdConsole) socketPath() string {
	return path.Join(c.lxdDir, "logs", c.instDir, qmpSocketName)
}

// shotsDir is where QEMU writes screendumps. It sits under the instance's
// devices directory, which the VM's AppArmor profile lets QEMU write.
func (c *lxdConsole) shotsDir() string {
	return path.Join(c.lxdDir, "devices", c.instDir, "shots")
}

// rawQemuArg is the QEMU argument that opens the extra QMP socket.
func (c *lxdConsole) rawQemuArg() string {
	return "-qmp unix:" + c.socketPath() + ",server=on,wait=off"
}

// privilegedCommands are what the console runs through sudo.
var privilegedCommands = []string{"socat", "install", "cat", "rm"}

// preflight fails early, before the instance exists, when host access
// cannot work: a non-root run with sudo never, or sudo that would prompt
// for a password, or socat missing.
func (c *lxdConsole) preflight(ctx context.Context, node string) error {
	if c.root && !c.useSudo() {
		return nil
	}
	if !c.useSudo() {
		return fmt.Errorf("node %q: console.sudo is never, but DART is not running as root; the QMP socket and screenshots under %s are root-only. Run DART as root or set console.sudo to auto",
			node, c.lxdDir)
	}
	hint := fmt.Sprintf("the console needs passwordless sudo for: %s. Add a sudoers rule such as `%s ALL=(root) NOPASSWD: %s`, or run DART as root",
		strings.Join(privilegedCommands, ", "), currentUser(), sudoersPaths(pathExists))
	if _, err := c.run.Run(ctx, "true"); err != nil {
		return fmt.Errorf("node %q: `sudo -n true` failed (%v); %s", node, err, hint)
	}
	if _, err := c.run.Run(ctx, "socat", "-V"); err != nil {
		if c.look != nil && c.look("socat") != nil {
			return fmt.Errorf("node %q: socat is not installed; install it (e.g. apt install socat): %v", node, err)
		}
		return fmt.Errorf("node %q: `sudo -n socat -V` failed (%v); %s", node, err, hint)
	}
	return nil
}

func currentUser() string {
	if u := os.Getenv("SUDO_USER"); u != "" {
		return u
	}
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return "<user>"
}

// securePath is the search path sudo uses on common distributions
// (secure_path in /etc/sudoers), in order. sudo resolves commands against
// it, not the caller's PATH, so the preflight looks there too.
var securePath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// securePathLookup returns the first secure_path entry holding name.
func securePathLookup(name string, exists func(string) bool) (string, error) {
	for _, dir := range securePath {
		if p := path.Join(dir, name); exists(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s not found in %s", name, strings.Join(securePath, ":"))
}

// sudoersPaths lists the privileged commands by the absolute path sudo
// would run, as sudoers requires; /usr/bin is assumed when one is missing.
func sudoersPaths(exists func(string) bool) string {
	paths := make([]string, 0, len(privilegedCommands))
	for _, name := range privilegedCommands {
		p, err := securePathLookup(name, exists)
		if err != nil {
			p = "/usr/bin/" + name
		}
		paths = append(paths, p)
	}
	return strings.Join(paths, ", ")
}

// hostRunner runs a host command and returns its stdout.
type hostRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// execRunner runs commands with an optional prefix such as "sudo -n".
type execRunner struct {
	prefix []string
}

// Run executes name with args, returning stdout. A failure's error
// includes the command's stderr.
func (r execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	argv := append(append(append([]string{}, r.prefix...), name), args...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, msg)
		}
		return nil, fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return stdout.Bytes(), nil
}

// qmpDialer opens a connection to the QMP socket at path.
type qmpDialer func(ctx context.Context, path string) (io.ReadWriteCloser, error)

// unixDial connects to the socket directly, which needs root.
func unixDial(ctx context.Context, path string) (io.ReadWriteCloser, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", path)
}

// processDialer speaks to the socket through a helper process's stdin and
// stdout, such as `sudo -n socat - UNIX-CONNECT:<path>`.
type processDialer struct {
	argv func(path string) []string
	// grace is how long Close waits at each step of stopping the helper;
	// zero means one second.
	grace time.Duration
}

// Dial starts the helper process.
func (p processDialer) Dial(_ context.Context, path string) (io.ReadWriteCloser, error) {
	argv := p.argv(path)
	cmd := exec.Command(argv[0], argv[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	pc := &processConn{cmd: cmd, stdin: stdin, stdout: stdout, name: argv[0], grace: p.grace}
	if pc.grace <= 0 {
		pc.grace = time.Second
	}
	cmd.Stderr = &pc.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting %s: %w", strings.Join(argv, " "), err)
	}
	return pc, nil
}

// processConn is a connection over a helper process's stdio. Close kills
// the process and waits for it, so no helper outlives its connection.
type processConn struct {
	name   string
	grace  time.Duration
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr lockedBuffer

	waitOnce sync.Once
	waitErr  error
}

func (c *processConn) Read(p []byte) (int, error) {
	n, err := c.stdout.Read(p)
	if errors.Is(err, io.EOF) {
		// The helper exited: its stderr says why (socket missing,
		// permission denied, sudo wanting a password)
		werr := c.wait()
		if msg := strings.TrimSpace(c.stderr.String()); msg != "" {
			return n, fmt.Errorf("%s exited: %s", c.name, msg)
		}
		if werr != nil {
			return n, fmt.Errorf("%s exited: %w", c.name, werr)
		}
	}
	return n, err
}

func (c *processConn) Write(p []byte) (int, error) {
	return c.stdin.Write(p)
}

// Close ends the helper and reaps it. Closing stdin comes first: socat
// exits on its own at end of input. A helper that lingers gets SIGTERM,
// which sudo relays to its child, and finally SIGKILL. Killing sudo
// outright would orphan a root-owned socat.
func (c *processConn) Close() error {
	_ = c.stdin.Close()
	_ = c.wait()
	return nil
}

// wait reaps the helper once, escalating signals after each grace period.
func (c *processConn) wait() error {
	c.waitOnce.Do(func() {
		done := make(chan error, 1)
		go func() { done <- c.cmd.Wait() }()
		for _, sig := range []os.Signal{nil, syscall.SIGTERM, os.Kill} {
			if sig != nil {
				_ = c.cmd.Process.Signal(sig)
			}
			select {
			case c.waitErr = <-done:
				return
			case <-time.After(c.grace):
			}
		}
		c.waitErr = <-done
	})
	return c.waitErr
}

// lockedBuffer is a bytes.Buffer safe for the process's writer goroutine
// and a reader.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
