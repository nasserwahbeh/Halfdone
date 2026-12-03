// Package config reads halfdone.yaml.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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

	databasePlaceholder = "{{database}}"
	outsidePlaceholder  = "{{outside}}"
)

var variablePattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Config is a whole halfdone.yaml.
type Config struct {
	// Database is the URL of the database to copy. It is never written to.
	Database string `yaml:"database"`
	// Proxy is the address the app connects to instead of PostgreSQL.
	Proxy   string   `yaml:"proxy"`
	App     App      `yaml:"app"`
	Action  Action   `yaml:"action"`
	Outside *Outside `yaml:"outside"`
	// Ignore lists what else to leave out of the comparison, as "table.column" or "table.*".
	Ignore []string `yaml:"ignore"`
	// Settle is how long nothing may change before the action counts as finished.
	Settle time.Duration `yaml:"settle"`
	// Timeout limits each step of a run: starting the app, delivering the action, and settling.
	Timeout time.Duration `yaml:"timeout"`

	directory string
}

// App says how to start the app and how to tell that it is up.
type App struct {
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

// Outside configures the stand-in for other services.
type Outside struct {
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

	loaded := Config{Proxy: defaultProxyAddress, Settle: defaultSettle, Timeout: defaultTimeout}
	if err := yaml.UnmarshalWithOptions([]byte(expanded), &loaded, yaml.Strict()); err != nil {
		return nil, fmt.Errorf("parse %s:\n%w", path, err)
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

// ResolveDirectory turns a path from the file into an absolute one.
func (c *Config) ResolveDirectory(path string) string {
	if filepath.IsAbs(path) {
		return path
	}

	return filepath.Join(c.directory, path)
}

// FillEnvironment replaces the placeholders in the app's environment.
func (c *Config) FillEnvironment(databaseURL string) map[string]string {
	outsideURL := ""
	if c.Outside != nil {
		outsideURL = "http://" + c.Outside.Listen
	}

	replacer := strings.NewReplacer(databasePlaceholder, databaseURL, outsidePlaceholder, outsideURL)
	filled := make(map[string]string, len(c.App.Env))

	for name, value := range c.App.Env {
		filled[name] = replacer.Replace(value)
	}

	return filled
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
		c.validateApp(),
		c.validateAction(),
		c.validateOutside(),
		c.validateIgnore(),
	)
}

func (c *Config) validateDatabase() error {
	parsed, err := url.Parse(c.Database)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || strings.Trim(parsed.Path, "/") == "" {
		return errors.New("- database must look like postgres://user:password@host:5432/name")
	}

	return nil
}

func (c *Config) validateApp() error {
	var problems []error

	if len(c.App.Command) == 0 {
		problems = append(problems, errors.New("- app.command is required"))
	}

	ready, err := url.Parse(c.App.Ready)
	if err != nil || (ready.Scheme != "http" && ready.Scheme != "https" && ready.Scheme != "tcp") {
		problems = append(problems, errors.New("- app.ready must be an http:// or tcp:// address"))
	}

	return errors.Join(problems...)
}

func (c *Config) validateAction() error {
	hasRequest := c.Action.Request != nil
	hasCommand := len(c.Action.Command) > 0

	if hasRequest == hasCommand {
		return errors.New("- action needs either a request or a command")
	}

	if hasRequest && (c.Action.Request.Method == "" || c.Action.Request.URL == "") {
		return errors.New("- action.request needs a method and a url")
	}

	return nil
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

func (c *Config) validateIgnore() error {
	for _, column := range c.Ignore {
		if !strings.Contains(column, ".") {
			return fmt.Errorf("- ignore entry %q must look like table.column or table.*", column)
		}
	}

	return nil
}
