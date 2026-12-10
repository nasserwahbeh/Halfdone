// Package app starts the app under test and kills it without warning.
package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	readyPollInterval = 25 * time.Millisecond
	readyProbeTimeout = 2 * time.Second
	outputDrainDelay  = 2 * time.Second
	killCommandGrace  = 5 * time.Second
)

// Settings describe how to start, probe and kill one process of the system under test.
type Settings struct {
	// Name is what the process is called in messages, such as "app" or "worker".
	Name        string
	Command     []string
	Directory   string
	Environment map[string]string
	// ReadyURL is an http address that answers, or a tcp address that accepts, once the app is up.
	ReadyURL string
	// KillCommand replaces killing the process when the app runs somewhere else, such as in a container.
	KillCommand []string
}

// Process is one running copy of the app.
type Process struct {
	settings Settings
	command  *exec.Cmd
	group    processGroup
	output   *tail
	exited   chan struct{}
	killOnce sync.Once
	killErr  error
}

// Start launches the app and returns without waiting for it to be ready.
func Start(settings Settings) (*Process, error) {
	output := &tail{}

	command := exec.Command(settings.Command[0], settings.Command[1:]...)
	command.Dir = settings.Directory
	command.Env = os.Environ()
	command.Stdout = output
	command.Stderr = output
	command.WaitDelay = outputDrainDelay

	for name, value := range settings.Environment {
		command.Env = append(command.Env, name+"="+value)
	}

	group, err := startInGroup(command)
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", strings.Join(settings.Command, " "), err)
	}

	started := &Process{
		settings: settings,
		command:  command,
		group:    group,
		output:   output,
		exited:   make(chan struct{}),
	}

	go func() {
		defer close(started.exited)
		_ = command.Wait()
	}()

	return started, nil
}

// WaitReady blocks until the app answers.
func (p *Process) WaitReady(ctx context.Context) error {
	probe, err := newProbe(p.settings.ReadyURL)
	if err != nil {
		return err
	}

	ticker := time.NewTicker(readyPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return p.AddOutput(fmt.Errorf("the %s did not answer at %s in time", p.settings.Name, p.settings.ReadyURL))
		case <-p.exited:
			return p.AddOutput(fmt.Errorf("the %s exited before it was ready", p.settings.Name))
		case <-ticker.C:
		}

		if probe(ctx) {
			return nil
		}
	}
}

// HasExited reports whether the process has ended, whether it was killed or stopped on its own.
func (p *Process) HasExited() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

// Kill ends the app and everything it started, without giving any of it a chance to clean up. Killing twice is fine.
func (p *Process) Kill(ctx context.Context) error {
	p.killOnce.Do(func() { p.killErr = p.kill(ctx) })

	return p.killErr
}

func (p *Process) kill(ctx context.Context) error {
	if len(p.settings.KillCommand) > 0 {
		if err := p.executeKillCommand(ctx); err != nil {
			return err
		}
	}

	if err := p.group.kill(); err != nil {
		return fmt.Errorf("kill the %s: %w", p.settings.Name, err)
	}

	select {
	case <-p.exited:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for the %s to die: %w", p.settings.Name, ctx.Err())
	}
}

// AddOutput appends the last thing the app printed to an error, which is often the real explanation.
func (p *Process) AddOutput(problem error) error {
	output := strings.TrimSpace(p.output.String())
	if output == "" {
		return problem
	}

	return fmt.Errorf("%w\n\nthe %s's last output was:\n%s", problem, p.settings.Name, output)
}

// executeKillCommand leaves the local process a moment to finish by itself. "docker run --rm", for one, only exits once
// the container is gone and its name is free again.
func (p *Process) executeKillCommand(ctx context.Context) error {
	output, err := exec.CommandContext(ctx, p.settings.KillCommand[0], p.settings.KillCommand[1:]...).CombinedOutput()

	select {
	case <-p.exited:
		return nil
	case <-ctx.Done():
	case <-time.After(killCommandGrace):
	}

	if err != nil {
		return fmt.Errorf("kill the %s: %w: %s", p.settings.Name, err, strings.TrimSpace(string(output)))
	}

	return nil
}

func newProbe(readyURL string) (func(ctx context.Context) bool, error) {
	parsed, err := url.Parse(readyURL)
	if err != nil {
		return nil, fmt.Errorf("read ready address: %w", err)
	}

	if parsed.Scheme == "tcp" {
		dialer := net.Dialer{Timeout: readyProbeTimeout}

		return func(ctx context.Context) bool {
			connection, err := dialer.DialContext(ctx, "tcp", parsed.Host)
			if err != nil {
				return false
			}

			return connection.Close() == nil
		}, nil
	}

	client := http.Client{Timeout: readyProbeTimeout, Transport: &http.Transport{DisableKeepAlives: true}}

	return func(ctx context.Context) bool {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, readyURL, nil)
		if err != nil {
			return false
		}

		response, err := client.Do(request)
		if err != nil {
			return false
		}

		return response.Body.Close() == nil && response.StatusCode < http.StatusInternalServerError
	}, nil
}
