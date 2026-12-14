package config

import (
	"bytes"
	"fmt"
	"gopkg.in/yaml.v3"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// NodeReference can be either a single node name (string) or multiple node names ([]string)
type NodeReference []string

// UnmarshalYAML implements custom unmarshaling for NodeReference
// It accepts either a single string or an array of strings
func (n *NodeReference) UnmarshalYAML(value *yaml.Node) error {
	// Try unmarshaling as a string first
	var single string
	if err := value.Decode(&single); err == nil {
		*n = NodeReference{single}
		return nil
	}

	// Try unmarshaling as an array of strings
	var multiple []string
	if err := value.Decode(&multiple); err == nil {
		*n = NodeReference(multiple)
		return nil
	}

	return fmt.Errorf("node must be a string or array of strings")
}

// MarshalYAML implements custom marshaling for NodeReference
// If there's only one node, marshal as a string; otherwise as an array
func (n NodeReference) MarshalYAML() (interface{}, error) {
	if len(n) == 1 {
		return n[0], nil
	}
	return []string(n), nil
}

// Configuration is the top-level configuration for the test suite
type Configuration struct {
	Suite    string            `json:"suite" yaml:"suite"`
	Vars     map[string]string `json:"vars" yaml:"vars"`
	Docker   *DockerConfig     `json:"docker" yaml:"docker"`
	Lxd      *LxdConfig        `json:"lxd" yaml:"lxd"`
	Setup    []*StepConfig     `json:"setup" yaml:"setup"`
	Teardown []*StepConfig     `json:"teardown" yaml:"teardown"`
	Nodes    []*NodeConfig     `json:"nodes" yaml:"nodes"`
	Tests    []*TestConfig     `json:"tests" yaml:"tests"`

	// SuiteDir is the directory holding the suite file. Every local path a
	// suite writes resolves against it (see ResolveLocalPath), so a suite
	// behaves the same regardless of where DART is invoked from. It is
	// empty for configurations built in memory.
	SuiteDir string `json:"-" yaml:"-"`
}

// DockerConfig is the configuration for Docker
type DockerConfig struct {
	Networks []*NetworkConfig `json:"networks" yaml:"networks"`
	Images   []*ImageConfig   `json:"images" yaml:"images"`
}

// LxdConfig is the configuration for LXD
type LxdConfig struct {
	Socket   string              `json:"socket" yaml:"socket"` // Unix socket path for local connections
	Project  *LxdProjectConfig   `json:"project" yaml:"project"`
	Networks []*LxdNetworkConfig `json:"networks" yaml:"networks"`
	Profiles []*LxdProfileConfig `json:"profiles" yaml:"profiles"`
	Images   []*LxdImageConfig   `json:"images" yaml:"images"`
}

// StepConfig is the configuration for a single setup/teardown step
type StepConfig struct {
	Name string        `json:"name" yaml:"name"`
	Node NodeReference `json:"node" yaml:"node"`
	Step StepDetails   `json:"step" yaml:"step"`
	// Doc describes the step for documentation built from the run.
	Doc     *DocConfig     `json:"doc,omitempty" yaml:"doc"`
	Loc     SourceLocation `json:"-" yaml:"-"`
	NodeLoc SourceLocation `json:"-" yaml:"-"`
	// SuiteDir carries the suite file's directory to step construction, so
	// local paths in options resolve against it rather than the working
	// directory.
	SuiteDir string `json:"-" yaml:"-"`
	// OptionLocs maps each option key to where it is written, so an error
	// about one option marks that option's line rather than the start of
	// the enclosing block.
	OptionLocs map[string]SourceLocation `json:"-" yaml:"-"`
	// Expanded is set on each copy made when one step entry names several
	// nodes, so per-node outputs such as screenshots can be told apart.
	Expanded bool `json:"-" yaml:"-"`
}

// StepDetails is the details of a single step
type StepDetails struct {
	Type    string                 `json:"type" yaml:"type"`
	Options map[string]interface{} `json:"options" yaml:"options"`
	TypeLoc SourceLocation         `json:"-" yaml:"-"`
}

// NodeConfig is the configuration for a single node
type NodeConfig struct {
	Name    string                 `json:"name" yaml:"name"`
	Type    string                 `json:"type" yaml:"type"`
	Options map[string]interface{} `json:"options" yaml:"options"`
	Facts   map[string]string      `json:"facts,omitempty" yaml:"facts,omitempty"`
	Loc     SourceLocation         `json:"-" yaml:"-"`
	TypeLoc SourceLocation         `json:"-" yaml:"-"`
	// SuiteDir carries the suite file's directory to node construction, so
	// local paths in options resolve against it rather than the working
	// directory.
	SuiteDir string `json:"-" yaml:"-"`
	// OptionLocs maps each option key to where it is written, so an error
	// about one option marks that option's line rather than the start of
	// the enclosing block.
	OptionLocs map[string]SourceLocation `json:"-" yaml:"-"`
	// NetworkIPLocs is where each entry of an lxd node's networks option
	// writes its ip, by entry index; zero where it writes none.
	NetworkIPLocs []SourceLocation `json:"-" yaml:"-"`
}

// TestConfig is the configuration for a single test
type TestConfig struct {
	Order    int                    `json:"-" yaml:"-"`
	Name     string                 `json:"name" yaml:"name"`
	Node     NodeReference          `json:"node" yaml:"node"`
	Setup    []string               `json:"setup" yaml:"setup"`
	Teardown []string               `json:"teardown" yaml:"teardown"`
	Type     string                 `json:"type" yaml:"type"`
	Options  map[string]interface{} `json:"options" yaml:"options"`
	// SkipIf/SkipUnless are commands run on the test's node before the
	// test; SkipIf skips when the command succeeds, SkipUnless skips when
	// it fails. Skipped tests report a distinct Skip status.
	SkipIf     string `json:"skip_if" yaml:"skip_if"`
	SkipUnless string `json:"skip_unless" yaml:"skip_unless"`
	// Retry reruns the test (command + evaluations) until it passes or the
	// timeout elapses — for eventually-consistent assertions.
	Retry *RetryConfig `json:"retry,omitempty" yaml:"retry,omitempty"`
	// Tags label the test for --only/--skip filtering.
	Tags []string `json:"tags,omitempty" yaml:"tags,omitempty"`
	// Doc describes the test for documentation built from the run.
	Doc     *DocConfig     `json:"doc,omitempty" yaml:"doc"`
	Loc     SourceLocation `json:"-" yaml:"-"`
	NodeLoc SourceLocation `json:"-" yaml:"-"`
	TypeLoc SourceLocation `json:"-" yaml:"-"`
	// OptionLocs maps each option key to where it is written, so an error
	// about one option marks that option's line rather than the start of
	// the enclosing block.
	OptionLocs map[string]SourceLocation `json:"-" yaml:"-"`
	// Expanded is set on each copy made when one test entry names several
	// nodes, so per-node outputs such as screenshots can be told apart.
	Expanded bool `json:"-" yaml:"-"`
}

// RetryConfig configures eventually-consistent retry for a test.
type RetryConfig struct {
	Timeout  float64 `json:"timeout" yaml:"timeout"`   // Seconds to keep retrying (required, > 0)
	Interval float64 `json:"interval" yaml:"interval"` // Seconds between attempts (default 2)
}

// NetworkConfig is the configuration for a single network
type NetworkConfig struct {
	Name    string `json:"name" yaml:"name"`
	Subnet  string `json:"subnet" yaml:"subnet"`
	Gateway string `json:"gateway" yaml:"gateway"`
}

// ImageConfig is the configuration for a single image
type ImageConfig struct {
	Name       string `json:"name" yaml:"name"`
	Tag        string `json:"tag" yaml:"tag"`
	Dockerfile string `json:"dockerfile" yaml:"dockerfile"`
}

// SudoConfig is the configuration for sudo abilities on a node
type SudoConfig struct {
	Password    string `json:"password" yaml:"password"`
	EnvVar      string `json:"env_var" yaml:"env_var"`
	VaultSecret string `json:"vault_secret" yaml:"vault_secret"`
}

// LxdNetworkConfig is the configuration for an LXD network
type LxdNetworkConfig struct {
	Name    string `json:"name" yaml:"name"`
	Type    string `json:"type" yaml:"type"` // "bridge", "ovn", etc.
	Subnet  string `json:"subnet" yaml:"subnet"`
	Gateway string `json:"gateway" yaml:"gateway"`
	// Nat controls ipv4.nat on the bridge. Defaults to true when omitted;
	// set to false for air-gapped networks where instances must not reach
	// the internet from the moment they boot.
	Nat *bool `json:"nat,omitempty" yaml:"nat,omitempty"`
	// IPv6 is the bridge's ipv6.address: auto, none, or the bridge's own
	// address with a prefix length such as fd42::1/64. When omitted the
	// loader sets it to none. A network an lxd node gives an IPv6 ip: must
	// set it to an address.
	IPv6 string `json:"ipv6,omitempty" yaml:"ipv6,omitempty"`
	// StatefulDHCPv6 is set by the loader when an lxd node gives this
	// network an IPv6 ip:, which LXD hands out only through stateful
	// DHCPv6.
	StatefulDHCPv6 bool `json:"-" yaml:"-"`
	// Loc is the entry's position in the suite file, for error messages
	Loc SourceLocation `json:"-" yaml:"-"`
	// IPv6Loc is where the entry's ipv6 key is written, if it is
	IPv6Loc SourceLocation `json:"-" yaml:"-"`
}

// LxdProfileConfig is the configuration for an LXD profile
type LxdProfileConfig struct {
	Name        string                      `json:"name" yaml:"name"`
	Description string                      `json:"description" yaml:"description"`
	Config      map[string]string           `json:"config" yaml:"config"`
	Devices     map[string]*LxdDeviceConfig `json:"devices" yaml:"devices"`
}

// LxdDeviceConfig is the configuration for an LXD device
type LxdDeviceConfig struct {
	Type string            `json:"type" yaml:"type"` // "disk", "nic", "unix-char", etc.
	Path string            `json:"path,omitempty" yaml:"path,omitempty"`
	Pool string            `json:"pool,omitempty" yaml:"pool,omitempty"`
	Name string            `json:"name,omitempty" yaml:"name,omitempty"`
	Opts map[string]string `json:"opts,omitempty" yaml:"opts,omitempty"`
}

// LxdImageConfig is the configuration for an LXD image
type LxdImageConfig struct {
	Alias    string `json:"alias" yaml:"alias"`
	Server   string `json:"server" yaml:"server"`
	Protocol string `json:"protocol" yaml:"protocol"` // "lxd" or "simplestreams"
}

// LxdProjectConfig is the configuration for an LXD project
type LxdProjectConfig struct {
	Name        string            `json:"name" yaml:"name"`
	Description string            `json:"description" yaml:"description"`
	Config      map[string]string `json:"config" yaml:"config"`
}

func LoadConfiguration(cfgPath string) (config *Configuration, err error) {
	return LoadConfigurationWithVars(cfgPath, nil)
}

// LoadConfigurationWithVars loads a configuration with CLI variable
// overrides applied on top of the suite's vars block.
func LoadConfigurationWithVars(cfgPath string, cliVars map[string]string) (config *Configuration, err error) {
	absPath, err := filepath.Abs(cfgPath)
	if err != nil {
		absPath = cfgPath
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}

	dir := filepath.Dir(absPath)

	return ParseConfigurationWithVars(data, dir, cliVars, absPath)
}

func ParseConfiguration(data []byte, location string, filePath ...string) (config *Configuration, err error) {
	return ParseConfigurationWithVars(data, location, nil, filePath...)
}

// ParseConfigurationWithVars parses a configuration after substituting
// {{var.name}} and {{env.NAME}} references. Variables come from the
// suite's vars block, overridden by cliVars (--var on the command line).
func ParseConfigurationWithVars(data []byte, location string, cliVars map[string]string, filePath ...string) (config *Configuration, err error) {
	// Any error carrying a YAML position becomes a located ConfigError on
	// the way out, so a syntax problem gets the same snippet a semantic one
	// gets. load_from shifts line numbers away from the file on disk, so
	// the conversion is skipped once it has been used: a snippet pointing
	// at the wrong line is worse than none.
	var fragments []string
	var usedLoadFrom bool
	defer func() {
		if err == nil {
			return
		}
		if !usedLoadFrom {
			if len(filePath) > 0 && filePath[0] != "" {
				err = AsConfigError(err, filePath[0])
			}
			return
		}
		// Line numbers refer to the assembled document rather than any file
		// on disk, so a snippet would point at nothing. Naming the spliced
		// fragments at least says where to look.
		err = fmt.Errorf("%w\n\nThis suite assembles fragments with !!load_from, so the position above refers to the combined document rather than a file on disk. The fragments are:\n  %s",
			err, strings.Join(fragments, "\n  "))
	}()

	processed, loaded, err := processLoadFromDirectives(data, location)
	fragments = loaded
	usedLoadFrom = len(loaded) > 0
	if err != nil {
		return nil, err
	}
	data = processed

	data, err = substituteVars(data, cliVars)
	if err != nil {
		return nil, err
	}

	config = &Configuration{}
	err = yaml.Unmarshal(data, config)
	if err != nil {
		return nil, err
	}

	// Extract line numbers before expansion (indices match 1:1 with YAML
	// sequences). Skipped when load_from inlined other files: the processed
	// buffer's line numbers no longer correspond to the file on disk, and a
	// snippet pointing at the wrong line is worse than none.
	if len(filePath) > 0 && filePath[0] != "" && !usedLoadFrom {
		extractLocations(data, filePath[0], config)
	}

	if err := validateConfiguration(config); err != nil {
		return nil, err
	}
	resolveLxdNetworkIPv6(config)

	// Expand multi-node configurations
	config.Setup = expandStepConfigs(config.Setup)
	config.Teardown = expandStepConfigs(config.Teardown)
	config.Tests = expandTestConfigs(config.Tests)

	for i, test := range config.Tests {
		test.Order = i
	}

	// Local paths resolve against the suite file's directory. Stamping it
	// onto each record is what lets step and node construction apply the
	// same rule without reaching back for global state.
	config.SuiteDir = location
	for _, step := range config.Setup {
		step.SuiteDir = location
	}
	for _, step := range config.Teardown {
		step.SuiteDir = location
	}
	for _, node := range config.Nodes {
		node.SuiteDir = location
	}

	if config.Docker != nil {
		for _, image := range config.Docker.Images {
			if image.Dockerfile == "" {
				continue
			}
			resolved, err := ResolveLocalPath(location, image.Dockerfile)
			if err != nil {
				return nil, err
			}
			image.Dockerfile = resolved
		}
	}

	return config, nil
}

var varRefRe = regexp.MustCompile(`\{\{\s*(var|env)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// yamlRiskyChars are characters that change YAML structure when a value is
// substituted into an unquoted position (comments, mappings, flow
// collections, anchors, tags, block scalars).
const yamlRiskyChars = "#:\"'{}[]&*!|>%@`,"

// substituteVars replaces {{var.name}} and {{env.NAME}} references in the
// raw YAML before unmarshaling, so substituted values land with native
// YAML types (a numeric var in a numeric position stays a number). The
// substitution is inline and single-line, so source locations survive.
//
// Rules enforced here, each guarding a real failure mode:
//   - values may not contain newlines (they would rewrite YAML structure)
//   - var values may reference env and other vars; cycles are errors
//   - references inside comments are ignored entirely (no failures on
//     documentation, no values spliced into comments)
//   - a value containing YAML-significant characters may only substitute
//     into a quoted position — unquoted, a '#' would silently truncate the
//     line and a ':' would corrupt the mapping
func substituteVars(data []byte, cliVars map[string]string) ([]byte, error) {
	// The vars block is read pre-substitution; CLI overrides win. A failed
	// head parse must not be swallowed: distinguish a broken document
	// (report the real YAML error) from a malformed vars block.
	var head struct {
		Vars map[string]string `yaml:"vars"`
	}
	if err := yaml.Unmarshal(data, &head); err != nil {
		var generic map[string]interface{}
		if gerr := yaml.Unmarshal(data, &generic); gerr != nil {
			return nil, gerr
		}
		return nil, fmt.Errorf("vars block is invalid: %w (quote values that contain {{...}} references)", err)
	}
	vars := make(map[string]string, len(head.Vars)+len(cliVars))
	for k, v := range head.Vars {
		vars[k] = v
	}
	for k, v := range cliVars {
		vars[k] = v
	}

	var missing []string
	resolveValue := func(text string) string {
		return varRefRe.ReplaceAllStringFunc(text, func(ref string) string {
			m := varRefRe.FindStringSubmatch(ref)
			kind, name := m[1], m[2]
			if kind == "env" {
				if value, ok := os.LookupEnv(name); ok {
					return value
				}
				missing = append(missing, "env."+name)
				return ref
			}
			if value, ok := vars[name]; ok {
				return value
			}
			missing = append(missing, "var."+name)
			return ref
		})
	}

	// Resolve references inside var values first (env and var alike), so a
	// var defined in terms of another substitutes fully resolved. Bounded
	// iteration turns definition cycles into errors instead of hangs.
	for round := 0; ; round++ {
		if round >= 10 {
			return nil, fmt.Errorf("var definitions reference each other too deeply or circularly")
		}
		changed := false
		for name, value := range vars {
			if resolved := resolveValue(value); resolved != value {
				vars[name] = resolved
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		missing = slices.Compact(missing)
		return nil, fmt.Errorf("unresolved references in var values: %s", strings.Join(missing, ", "))
	}
	for name, value := range vars {
		if strings.ContainsAny(value, "\n\r") {
			return nil, fmt.Errorf("var %q contains a newline; variable values must be single-line", name)
		}
		// A cycle converges to a self-referential fixed point rather than
		// iterating forever — any ref still present after resolution is one
		if varRefRe.MatchString(value) {
			return nil, fmt.Errorf("var %q could not be fully resolved (circular or self-referential definition)", name)
		}
	}

	// Manual replacement loop: each match needs its line context to skip
	// comments and to reject risky values in unquoted positions.
	matches := varRefRe.FindAllSubmatchIndex(data, -1)
	if len(matches) == 0 && len(missing) == 0 {
		return data, nil
	}
	var out bytes.Buffer
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		kind := string(data[m[2]:m[3]])
		name := string(data[m[4]:m[5]])

		lineStart := bytes.LastIndexByte(data[:start], '\n') + 1
		linePrefix := string(data[lineStart:start])

		// References inside comments are inert: no resolution, no failure
		if inYAMLComment(linePrefix) {
			continue
		}

		var value string
		var ok bool
		if kind == "var" {
			value, ok = vars[name]
		} else {
			value, ok = os.LookupEnv(name)
		}
		if !ok {
			missing = append(missing, kind+"."+name)
			continue
		}
		if strings.ContainsAny(value, "\n\r") {
			return nil, fmt.Errorf("%s.%s value contains a newline; variable values must be single-line", kind, name)
		}
		if strings.ContainsAny(value, yamlRiskyChars) && !inQuotedContext(linePrefix) {
			return nil, fmt.Errorf("%s.%s value %q contains YAML-significant characters; quote the reference (e.g. \"{{%s.%s}}\")", kind, name, value, kind, name)
		}

		out.Write(data[last:start])
		out.WriteString(value)
		last = end
	}
	out.Write(data[last:])

	if len(missing) > 0 {
		slices.Sort(missing)
		missing = slices.Compact(missing)
		return nil, fmt.Errorf("unresolved references: %s (define in the vars block, pass --vars, or set the environment variable)", strings.Join(missing, ", "))
	}
	return out.Bytes(), nil
}

// inYAMLComment reports whether the position after linePrefix sits in a
// comment: an unquoted '#' appears earlier on the line.
func inYAMLComment(linePrefix string) bool {
	inSingle, inDouble := false, false
	for _, r := range linePrefix {
		switch r {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble {
				return true
			}
		}
	}
	return false
}

// inQuotedContext reports whether the position after linePrefix is inside
// a single- or double-quoted scalar (an odd number of unescaped quotes
// precede it on the line).
func inQuotedContext(linePrefix string) bool {
	inSingle, inDouble := false, false
	for _, r := range linePrefix {
		switch r {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		}
	}
	return inSingle || inDouble
}

// validateConfiguration rejects configurations that would otherwise fail
// obscurely (or worse, silently) later: duplicate or unnamed nodes, and
// steps/tests that reference no node. A step or test with a missing or
// empty `node:` used to be silently dropped during expansion — a suite
// could pass with fewer tests than written, which is the same
// false-positive class as skips rendering as passes.
func validateConfiguration(cfg *Configuration) error {
	seen := make(map[string]bool, len(cfg.Nodes))
	for _, node := range cfg.Nodes {
		if node.Name == "" {
			return &ConfigError{Message: "node has no name", Location: node.Loc}
		}
		if seen[node.Name] {
			return &ConfigError{
				Message:  fmt.Sprintf("duplicate node name %q", node.Name),
				Location: node.Loc,
			}
		}
		seen[node.Name] = true
	}

	for _, step := range cfg.Setup {
		if len(step.Node) == 0 {
			return &ConfigError{
				Message:  fmt.Sprintf("setup step %q references no node", step.Name),
				Location: step.Loc,
			}
		}
	}
	for _, step := range cfg.Teardown {
		if len(step.Node) == 0 {
			return &ConfigError{
				Message:  fmt.Sprintf("teardown step %q references no node", step.Name),
				Location: step.Loc,
			}
		}
	}
	for _, test := range cfg.Tests {
		if len(test.Node) == 0 {
			return &ConfigError{
				Message:  fmt.Sprintf("test %q references no node", test.Name),
				Location: test.Loc,
			}
		}
	}
	if err := validateLxdNetworkIPv6(cfg.Lxd); err != nil {
		return err
	}
	if err := validateLxdNodeAddresses(cfg); err != nil {
		return err
	}
	if err := validateCheckpoints(cfg); err != nil {
		return err
	}
	if err := validateDocs(cfg); err != nil {
		return err
	}
	return validateLxdProjectNetworks(cfg.Lxd)
}

// validateLxdProjectNetworks rejects networks that LXD would refuse to
// create in the suite project. DART creates every lxd.networks entry as a
// bridge, and a project with features.networks enabled accepts only OVN
// networks. DART turns the feature off for every suite project unless the
// project's config sets it, so only an explicit "true" is an error.
func validateLxdProjectNetworks(lxd *LxdConfig) error {
	if lxd == nil || lxd.Project == nil || len(lxd.Networks) == 0 {
		return nil
	}
	if lxd.Project.Config["features.networks"] != "true" {
		return nil
	}
	net := lxd.Networks[0]
	return &ConfigError{
		Message: fmt.Sprintf(`lxd network %q is a bridge, but project %q sets features.networks: "true", `+
			"and LXD allows only OVN networks in a project with its own networks. "+
			`Remove the setting or set it to "false": the bridge is then created in the default project, `+
			"where the suite project's instances can use it, and is still removed at teardown",
			net.Name, lxd.Project.Name),
		Location: net.Loc,
	}
}

func processLoadFromDirectives(data []byte, location string) (processed []byte, fragments []string, err error) {
	lines := strings.Split(string(data), "\n")
	var outputLines []string

	for lineNum, line := range lines {
		if strings.Contains(line, "!!load_from(") {
			startIdx := strings.Index(line, "!!load_from(") + len("!!load_from(")
			endIdx := strings.Index(line[startIdx:], ")")
			if endIdx < 0 {
				return nil, nil, fmt.Errorf("malformed !!load_from directive on line %d: missing closing parenthesis", lineNum+1)
			}
			dir := line[startIdx : startIdx+endIdx]

			loadedData, loaded, err := loadFromDirectory(filepath.Join(location, dir))
			if err != nil {
				return nil, nil, err
			}
			fragments = append(fragments, loaded...)
			indentedLoadedData := indent(loadedData, "  ") // Indent the loaded data
			outputLines = append(outputLines, fmt.Sprintf("%s\n%s", line[:startIdx-len("!!load_from(")], indentedLoadedData))
		} else {
			outputLines = append(outputLines, line)
		}
	}

	return []byte(strings.Join(outputLines, "\n")), fragments, nil
}

func loadFromDirectory(dir string) ([]byte, []string, error) {
	var buffer bytes.Buffer
	var fragments []string

	err := filepath.Walk(dir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && (strings.HasSuffix(info.Name(), ".yaml") || strings.HasSuffix(info.Name(), ".yml")) {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			buffer.Write(stripDocumentMarkers(data))
			buffer.WriteString("\n")
			fragments = append(fragments, path)
		}
		return nil
	})

	if err != nil {
		return nil, nil, err
	}

	return buffer.Bytes(), fragments, nil
}

// stripDocumentMarkers removes the leading `---` and trailing `...` that mark
// a standalone YAML document.
//
// Fragments are spliced into an enclosing document and then indented, so a
// separator would land as an indented `  ---` mid-document and break the
// parse. Every suite example in this repository opens with `---`, so copying
// one into a load_from directory hit this immediately.
func stripDocumentMarkers(data []byte) []byte {
	lines := strings.Split(string(data), "\n")

	// Leading separator, after any blank or comment lines that precede it
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "---" {
			lines = append(lines[:i], lines[i+1:]...)
		}
		break
	}

	// Trailing end-of-document marker
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		if trimmed == "..." {
			lines = append(lines[:i], lines[i+1:]...)
		}
		break
	}

	return []byte(strings.Join(lines, "\n"))
}

func indent(data []byte, prefix string) string {
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = prefix + line
		}
	}
	return strings.Join(lines, "\n")
}

// expandStepConfigs expands step configurations with multiple nodes into individual step configs
func expandStepConfigs(configs []*StepConfig) []*StepConfig {
	var expanded []*StepConfig
	for _, cfg := range configs {
		if len(cfg.Node) == 1 {
			// Single node - keep as is
			expanded = append(expanded, cfg)
		} else {
			// Multiple nodes - create a copy for each node
			for _, nodeName := range cfg.Node {
				// Create a copy of the config
				newCfg := &StepConfig{
					Name:       cfg.Name,
					Node:       NodeReference{nodeName},
					Step:       cfg.Step,
					Doc:        cfg.Doc,
					Loc:        cfg.Loc,
					NodeLoc:    cfg.NodeLoc,
					OptionLocs: cfg.OptionLocs,
					Expanded:   true,
				}
				expanded = append(expanded, newCfg)
			}
		}
	}
	return expanded
}

// TypeConsistency names the one test type that compares results ACROSS
// nodes, so its node list must survive expansion intact.
const TypeConsistency = "consistency"

// expandTestConfigs expands test configurations with multiple nodes into individual test configs
func expandTestConfigs(configs []*TestConfig) []*TestConfig {
	var expanded []*TestConfig
	for _, cfg := range configs {
		if cfg.Type == TypeConsistency || len(cfg.Node) == 1 {
			// Single node - keep as is
			expanded = append(expanded, cfg)
		} else {
			// Multiple nodes - create a copy for each node. Setup/Teardown
			// slices are cloned: fact-template rendering rewrites their
			// entries in place per node, so sharing the backing array would
			// leak one node's rendered values into its siblings.
			for _, nodeName := range cfg.Node {
				newCfg := &TestConfig{
					Order:      cfg.Order,
					Name:       cfg.Name,
					Node:       NodeReference{nodeName},
					Setup:      slices.Clone(cfg.Setup),
					Teardown:   slices.Clone(cfg.Teardown),
					Type:       cfg.Type,
					Options:    cfg.Options,
					SkipIf:     cfg.SkipIf,
					SkipUnless: cfg.SkipUnless,
					Retry:      cfg.Retry,
					Tags:       slices.Clone(cfg.Tags),
					Doc:        cfg.Doc,
					Loc:        cfg.Loc,
					NodeLoc:    cfg.NodeLoc,
					TypeLoc:    cfg.TypeLoc,
					OptionLocs: cfg.OptionLocs,
					Expanded:   true,
				}
				expanded = append(expanded, newCfg)
			}
		}
	}
	return expanded
}
