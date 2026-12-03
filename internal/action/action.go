// Package action delivers the one thing being tested, such as a webhook or a job.
package action

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

const (
	redeliveries       = 3
	redeliveryInterval = 250 * time.Millisecond
	maxBodySize        = 64 << 10
	shownOutputSize    = 300
)

// ErrRejected means the app was reachable but refused or failed the action.
var ErrRejected = errors.New("the app rejected the action")

// Request is an HTTP request to send.
type Request struct {
	Method  string            `yaml:"method"`
	URL     string            `yaml:"url"`
	Headers map[string]string `yaml:"headers"`
	Body    string            `yaml:"body"`
}

// Action is either a request or a command.
type Action struct {
	Request   *Request
	Command   []string
	Directory string
}

// String describes the action in a few words.
func (a Action) String() string {
	if a.Request != nil {
		return a.Request.Method + " " + a.Request.URL
	}

	return strings.Join(a.Command, " ")
}

// Deliver performs the action once and describes the answer.
func (a Action) Deliver(ctx context.Context) (answer string, err error) {
	if a.Request != nil {
		return a.sendRequest(ctx)
	}

	return a.executeCommand(ctx)
}

// Redeliver performs the action until the app accepts it, the way a queue or a webhook sender would.
func (a Action) Redeliver(ctx context.Context) (answer string, err error) {
	for range redeliveries {
		answer, err = a.Deliver(ctx)
		if err == nil {
			return answer, nil
		}

		select {
		case <-ctx.Done():
			return answer, err
		case <-time.After(redeliveryInterval):
		}
	}

	return answer, err
}

func (a Action) sendRequest(ctx context.Context) (string, error) {
	request, err := http.NewRequestWithContext(ctx, a.Request.Method, a.Request.URL, strings.NewReader(a.Request.Body))
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}

	request.Close = true

	for name, value := range a.Request.Headers {
		request.Header.Set(name, value)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("send request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(response.Body, maxBodySize))
	if err != nil {
		return "", fmt.Errorf("read response: %w", err)
	}

	answer := strings.TrimSpace(response.Status + " " + shorten(string(body)))
	if response.StatusCode >= http.StatusBadRequest {
		return answer, fmt.Errorf("%w: %s", ErrRejected, answer)
	}

	return answer, nil
}

func (a Action) executeCommand(ctx context.Context) (string, error) {
	command := exec.CommandContext(ctx, a.Command[0], a.Command[1:]...)
	command.Dir = a.Directory

	output, err := command.CombinedOutput()
	answer := shorten(string(output))

	if err != nil {
		return answer, fmt.Errorf("%w: %w: %s", ErrRejected, err, answer)
	}

	return answer, nil
}

func shorten(text string) string {
	runes := []rune(strings.Join(strings.Fields(text), " "))
	if len(runes) <= shownOutputSize {
		return string(runes)
	}

	return string(runes[:shownOutputSize]) + "…"
}
