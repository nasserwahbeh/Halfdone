// Package outside stands in for the services an app calls, so that calls made twice can be counted.
package outside

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const (
	idempotencyHeader = "Idempotency-Key"
	defaultBody       = "{}"
	readHeaderTimeout = 10 * time.Second
)

// Reply is the canned answer to one kind of request.
type Reply struct {
	Method  string            `yaml:"method"`
	Path    string            `yaml:"path"`
	Status  int               `yaml:"status"`
	Headers map[string]string `yaml:"headers"`
	Body    string            `yaml:"body"`
}

// Service answers every request and remembers the ones that change something.
type Service struct {
	server  *http.Server
	replies []Reply

	mu    sync.Mutex
	line  *timeline.Timeline
	calls map[string]int
	keys  map[string]bool
}

// Listen opens a stand-in service. Requests without a matching reply get an empty JSON object.
func Listen(address string, replies []Reply) (*Service, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen for outside calls: %w", err)
	}

	opened := &Service{replies: replies, calls: map[string]int{}, keys: map[string]bool{}}
	opened.server = &http.Server{Handler: opened, ReadHeaderTimeout: readHeaderTimeout}

	go func() { _ = opened.server.Serve(listener) }()

	return opened, nil
}

// SetTimeline reports calls to another timeline without forgetting the ones already made.
func (s *Service) SetTimeline(line *timeline.Timeline) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.line = line
}

// Forget starts counting from zero.
func (s *Service) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()

	clear(s.calls)
	clear(s.keys)
}

// Calls returns how many times each call took effect.
func (s *Service) Calls() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return maps.Clone(s.calls)
}

// Close stops the service.
func (s *Service) Close() error {
	if err := s.server.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("close outside service: %w", err)
	}

	return nil
}

// ServeHTTP accepts the call first and answers second, like any real service would.
func (s *Service) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	// Answering while the body is still arriving can reset the connection under the app.
	if _, err := io.Copy(io.Discard, request.Body); err != nil {
		panic(http.ErrAbortHandler)
	}

	if s.hasPulledPlug(request) {
		panic(http.ErrAbortHandler)
	}

	reply := s.findReply(request)
	for name, value := range reply.Headers {
		writer.Header().Set(name, value)
	}

	if writer.Header().Get("Content-Type") == "" {
		writer.Header().Set("Content-Type", "application/json")
	}

	writer.WriteHeader(reply.Status)
	_, _ = writer.Write([]byte(reply.Body))
}

func (s *Service) hasPulledPlug(request *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.line == nil || s.line.IsFrozen() {
		return true
	}

	if request.Method == http.MethodGet || request.Method == http.MethodHead || request.Method == http.MethodOptions {
		return false
	}

	call := request.Method + " " + request.URL.Path

	if key := request.Header.Get(idempotencyHeader); key != "" {
		identity := call + " " + key
		if s.keys[identity] {
			return false
		}

		s.keys[identity] = true
	}

	s.calls[call]++

	return s.line.RecordCall(call)
}

func (s *Service) findReply(request *http.Request) Reply {
	for _, reply := range s.replies {
		if reply.Method == request.Method && reply.Path == request.URL.Path {
			return reply
		}
	}

	return Reply{Status: http.StatusOK, Body: defaultBody}
}
