// Package config reads halfdone.yaml.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/nasserwahbeh/halfdone/internal/action"
	"github.com/nasserwahbeh/halfdone/internal/outside"
)

const (
	defaultProxyAddress = "127.0.0.1:6543"
	defaultSettle       = 300 * time.Millisecond
	defaultTimeout      = 30 * time.Second
	defaultProcessName  = "app"

	databasePlaceholder     = "{{database}}"
	databasePortPlaceholder = "{{database_port}}"
	outsidePlaceholder      = "{{outside}}"
	outsidePortPlaceholder  = "{{outside_port}}"
	copyPlaceholder         = "{{copy}}"
)

var (
	variablePattern    = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	processNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// Fault is what happens at a permanent step.
type Fault string

const (
	// Crash stops every process at once, as a power cut would, and starts them all again.
	Crash Fault = "crash"
	// Kill stops only the process that took the step and starts it again while the others keep running.
	Kill Fault = "kill"
	// Disconnect cuts the connections of the process that took the step and lets it live on.
	Disconnect Fault = "disconnect"
)

// Config is a whole halfdone.yaml.
type Config struct {
	// Database is the URL of the database to copy. It is never written to.
	Database string `yaml:"database"`
	// Proxy is the address the first process connects to instead of PostgreSQL. Each further process gets the next
	// port.
	Proxy string `yaml:"proxy"`
	// App is the one process to test. Processes takes its place for a system made of several.
	App       Process   `yaml:"app"`
	Processes []Process `yaml:"processes"`
	Action    Action    `yaml:"action"`
	// Copies is how many copies of the action are delivered at the same time. {{copy}} in the action becomes 1, 2, …
	Copies int `yaml:"copies"`
	// Resume is what is delivered after a crash.
	Resume Resume `yaml:"resume"`
	// Done is a query that returns true once the action has finished, for systems that finish it in the background.
	Done string `yaml:"done"`
	// Faults lists what to do at every permanent step. Each one gets its own run.
	Faults []Fault `yaml:"faults"`
	// Outage is how long a disconnected process stays cut off.
	Outage  time.Duration `yaml:"outage"`
	Outside *Outside      `yaml:"outside"`
	// Ignore lists what else to leave out of the comparison, as "table.column", "table.*" or a pattern such as
	// "dbos.*.*" for a whole schema.
	Ignore []string `yaml:"ignore"`
	// Background lists the tables a system writes to on its own, such as heartbeats. Writes to them are not steps.
	Background []string `yaml:"background"`
	// Idle is how long the system is watched before the action, to learn what it writes on its own.
	Idle time.Duration `yaml:"idle"`
	// Settle is how long nothing may change before the action counts as finished.
	Settle time.Duration `yaml:"settle"`
	// Timeout limits each step of a run: starting the app, delivering the action, and settling.
	Timeout time.Duration `yaml:"timeout"`

	directory string
}

// Process says how to start one process, how to tell that it is up, and how to kill it.
type Process struct {
	Name      string            `yaml:"name"`
	Command   []string          `yaml:"command"`
	Directory string            `yaml:"directory"`
	Env       map[string]string `yaml:"env"`
	Ready     string            `yaml:"ready"`
	Kill      []string          `yaml:"kill"`
}

// Action is the thing to test. Exactly one field is set.
type Action struct {
	Request *action.Request `yaml:"request"`
	Command []string        `yaml:"command"`
}

// Resume is what is delivered after a crash: the action again (the default), nothing at all, or an action of its own.
type Resume struct {
	DeliversNothing bool
	Own             *Action
}

// Outside configures the stand-in for other services.
type Outside struct {
	// Listen is the address the first process calls. Each further process gets the next port.
	Listen  string          `yaml:"listen"`
	Replies []outside.Reply `yaml:"replies"`
}

// Load reads and checks the file at path.
func Load(path string) (*Config, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	expanded, err := expandVariables(string(content))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	loaded := Config{Proxy: defaultProxyAddress, Copies: 1, Settle: defaultSettle, Timeout: defaultTimeout}
	if err := yaml.UnmarshalWithOptions([]byte(expanded), &loaded, yaml.Strict()); err != nil {
		return nil, fmt.Errorf("parse %s:\n%w", path, err)
	}

	if len(loaded.Faults) == 0 {
		loaded.Faults = []Fault{Crash}
	}

	if loaded.Idle == 0 {
		loaded.Idle = loaded.Settle
	}

	if err := loaded.validate(); err != nil {
		return nil, fmt.Errorf("%s is incomplete:\n%w", path, err)
	}

	loaded.directory, err = filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("locate config: %w", err)
	}

	return &loaded, nil
}

// UnmarshalYAML reads either a word, "same" or "nothing", or a request or command of its own.
func (r *Resume) UnmarshalYAML(unmarshal func(any) error) error {
	var word string
	if err := unmarshal(&word); err == nil {
		switch word {
		case "same":
			*r = Resume{}
			return nil
		case "nothing":
			*r = Resume{DeliversNothing: true}
			return nil
		default:
			return fmt.Errorf("resume must be same, nothing, or a request or command, not %q", word)
		}
	}

	var own Action
	if err := unmarshal(&own); err != nil {
		return err
	}

	*r = Resume{Own: &own}

	return nil
}

// ListProcesses returns every process in the order they start, with the single app as one named "app".
func (c *Config) ListProcesses() []Process {
	if len(c.Processes) > 0 {
		return c.Processes
	}

	single := c.App
	single.Name = defaultProcessName

	return []Process{single}
}

// ResolveDirectory turns a path from the file into an absolute one.
func (c *Config) ResolveDirectory(path string) string {
	if filepath.IsAbs(path) {
		return path
	}

	return filepath.Join(c.directory, path)
}

// ProxyAddress is where the process at the given position connects instead of PostgreSQL.
func (c *Config) ProxyAddress(position int) string {
	return shiftPort(c.Proxy, position)
}

// OutsideAddress is where the process at the given position calls the stand-in service, or "" without one.
func (c *Config) OutsideAddress(position int) string {
	if c.Outside == nil {
		return ""
	}

	return shiftPort(c.Outside.Listen, position)
}

// Placeholders returns what each placeholder stands for in the process at the given position.
func (c *Config) Placeholders(position int, databaseURL string) *strings.Replacer {
	outsideURL, outsidePort := "", ""
	if address := c.OutsideAddress(position); address != "" {
		outsideURL = "http://" + address
		_, outsidePort, _ = net.SplitHostPort(address)
	}

	_, databasePort, _ := net.SplitHostPort(c.ProxyAddress(position))

	return strings.NewReplacer(
		databasePlaceholder, databaseURL,
		databasePortPlaceholder, databasePort,
		outsidePlaceholder, outsideURL,
		outsidePortPlaceholder, outsidePort,
	)
}

// FillAction returns a copy of an action with {{copy}} replaced by the copy's number.
func FillAction(original Action, copyNumber int) Action {
	replacer := strings.NewReplacer(copyPlaceholder, strconv.Itoa(copyNumber))
	filled := Action{Command: FillAll(replacer, original.Command)}

	if original.Request != nil {
		request := *original.Request
		request.URL = replacer.Replace(request.URL)
		request.Body = replacer.Replace(request.Body)
		request.Headers = make(map[string]string, len(original.Request.Headers))

		for name, value := range original.Request.Headers {
			request.Headers[name] = replacer.Replace(value)
		}

		filled.Request = &request
	}

	return filled
}

// FillAll replaces placeholders in every argument.
func FillAll(replacer *strings.Replacer, arguments []string) []string {
	if arguments == nil {
		return nil
	}

	filled := make([]string, len(arguments))
	for i, argument := range arguments {
		filled[i] = replacer.Replace(argument)
	}

	return filled
}

// MatchesPattern reports whether a "table.column" name fits an ignore or background pattern.
func MatchesPattern(pattern, name string) bool {
	isMatch, err := path.Match(pattern, name)

	return err == nil && isMatch
}

// shiftPort moves an address's port up by offset.
func shiftPort(address string, offset int) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil || offset == 0 {
		return address
	}

	number, err := strconv.Atoi(port)
	if err != nil {
		return address
	}

	return net.JoinHostPort(host, strconv.Itoa(number+offset))
}

// expandVariables fills in ${NAME} from the environment, so that secrets can stay out of the file.
func expandVariables(content string) (string, error) {
	var problems []error

	expanded := variablePattern.ReplaceAllStringFunc(content, func(reference string) string {
		name := variablePattern.FindStringSubmatch(reference)[1]

		value, isSet := os.LookupEnv(name)
		if !isSet {
			problems = append(problems, fmt.Errorf("the environment variable %s is not set", name))
		}

		return value
	})

	return expanded, errors.Join(problems...)
}

func (c *Config) validate() error {
	return errors.Join(
		c.validateDatabase(),
		c.validateProcesses(),
		validateAction("action", c.Action),
		c.validateResume(),
		c.validateRun(),
		c.validateOutside(),
		c.validatePatterns(),
	)
}

func (c *Config) validateDatabase() error {
	parsed, err := url.Parse(c.Database)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || strings.Trim(parsed.Path, "/") == "" {
		return errors.New("- database must look like postgres://user:password@host:5432/name")
	}

	return nil
}

func (c *Config) validateProcesses() error {
	hasApp := len(c.App.Command) > 0 || c.App.Ready != ""

	switch {
	case hasApp && len(c.Processes) > 0:
		return errors.New("- use either app or processes, not both")
	case len(c.Processes) == 0:
		return validateProcess("app", c.App)
	}

	var problems []error

	seen := map[string]bool{}

	for i, process := range c.Processes {
		place := fmt.Sprintf("processes[%d]", i)

		if !processNamePattern.MatchString(process.Name) {
			problems = append(problems, fmt.Errorf("- %s.name must be lowercase letters, digits and dashes", place))
		}

		if seen[process.Name] {
			problems = append(problems, fmt.Errorf("- %s.name %q is used twice", place, process.Name))
		}

		seen[process.Name] = true

		problems = append(problems, validateProcess(place, process))
	}

	return errors.Join(problems...)
}

func validateProcess(place string, process Process) error {
	var problems []error

	if len(process.Command) == 0 {
		problems = append(problems, fmt.Errorf("- %s.command is required", place))
	}

	ready, err := url.Parse(process.Ready)
	if err != nil || (ready.Scheme != "http" && ready.Scheme != "https" && ready.Scheme != "tcp") {
		problems = append(problems, fmt.Errorf("- %s.ready must be an http:// or tcp:// address", place))
	}

	return errors.Join(problems...)
}

func validateAction(place string, checked Action) error {
	hasRequest := checked.Request != nil
	hasCommand := len(checked.Command) > 0

	if hasRequest == hasCommand {
		return fmt.Errorf("- %s needs either a request or a command", place)
	}

	if hasRequest && (checked.Request.Method == "" || checked.Request.URL == "") {
		return fmt.Errorf("- %s.request needs a method and a url", place)
	}

	return nil
}

func (c *Config) validateResume() error {
	if c.Resume.Own == nil {
		return nil
	}

	return validateAction("resume", *c.Resume.Own)
}

func (c *Config) validateRun() error {
	var problems []error

	if c.Copies < 1 {
		problems = append(problems, errors.New("- copies must be at least 1"))
	}

	for _, fault := range c.Faults {
		if !slices.Contains([]Fault{Crash, Kill, Disconnect}, fault) {
			problems = append(problems, fmt.Errorf("- fault %q must be crash, kill or disconnect", fault))
		}
	}

	if c.Outage < 0 || c.Idle < 0 || c.Settle < 0 {
		problems = append(problems, errors.New("- outage, idle and settle cannot be negative"))
	}

	return errors.Join(problems...)
}

func (c *Config) validateOutside() error {
	if c.Outside == nil {
		return nil
	}

	if c.Outside.Listen == "" {
		return errors.New("- outside.listen is required")
	}

	for i, reply := range c.Outside.Replies {
		if reply.Method == "" || reply.Path == "" || reply.Status == 0 {
			return fmt.Errorf("- outside.replies[%d] needs a method, a path and a status", i)
		}
	}

	return nil
}

func (c *Config) validatePatterns() error {
	var problems []error

	for _, column := range c.Ignore {
		if !strings.Contains(column, ".") {
			problems = append(problems, fmt.Errorf("- ignore entry %q must look like table.column or table.*", column))
		}
	}

	for _, table := range c.Background {
		if strings.Count(table, ".") > 1 {
			problems = append(problems, fmt.Errorf("- background entry %q must name tables, like jobs or worker.*", table))
		}
	}

	for _, pattern := range slices.Concat(c.Ignore, c.Background) {
		if _, err := path.Match(pattern, ""); err != nil {
			problems = append(problems, fmt.Errorf("- %q is not a valid pattern", pattern))
		}
	}

	return errors.Join(problems...)
}
