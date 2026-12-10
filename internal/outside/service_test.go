package outside

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

func TestServiceCountsWhatTookEffect(t *testing.T) {
	service, server := startService(t, timeline.Target{})

	send(t, server, http.MethodGet, "/charges", "")
	send(t, server, http.MethodPost, "/charges", "")
	send(t, server, http.MethodPost, "/charges", "")
	send(t, server, http.MethodPost, "/refunds", "key-1")
	send(t, server, http.MethodPost, "/refunds", "key-1")

	calls := service.Calls()
	if len(calls) != 2 || calls["POST /charges"] != 2 || calls["POST /refunds"] != 1 {
		t.Errorf("calls are %v", calls)
	}

	service.Forget()
	send(t, server, http.MethodPost, "/refunds", "key-1")

	if calls := service.Calls(); len(calls) != 1 || calls["POST /refunds"] != 1 {
		t.Errorf("calls after forgetting are %v", calls)
	}
}

func TestServiceAnswersWithMatchingReply(t *testing.T) {
	_, server := startService(t, timeline.Target{})

	if status, body := send(t, server, http.MethodPost, "/charges", ""); status != http.StatusCreated || body != "charged" {
		t.Errorf("got %d %q", status, body)
	}

	if status, body := send(t, server, http.MethodPost, "/elsewhere", ""); status != http.StatusOK || body != defaultBody {
		t.Errorf("got %d %q", status, body)
	}
}

func TestServiceAcceptsTheCallItNeverAnswers(t *testing.T) {
	charge := timeline.Moment{Kind: timeline.Outside, Process: "app", Steps: []string{"POST /charges"}}
	service, server := startService(t, timeline.Target{Signature: charge.Signature(), Occurrence: 1})

	response, err := server.Client().Post(server.URL+"/charges", "text/plain", strings.NewReader("10"))
	if err == nil {
		_ = response.Body.Close()
		t.Fatal("the app heard back")
	}

	if service.Calls()["POST /charges"] != 1 {
		t.Error("the call did not take effect")
	}
}

func startService(t *testing.T, target timeline.Target) (*Service, *httptest.Server) {
	t.Helper()

	line := timeline.New(func(context.Context) (uint64, error) { return 0, nil }, timeline.Plan{Target: target})
	if err := line.Open(t.Context()); err != nil {
		t.Fatal(err)
	}

	service := newService([]Reply{{Method: http.MethodPost, Path: "/charges", Status: http.StatusCreated, Body: "charged"}})
	service.SetTimeline(line)

	server := httptest.NewServer(service.handlerFor("app"))
	t.Cleanup(server.Close)

	return service, server
}

func send(t *testing.T, server *httptest.Server, method, path, key string) (status int, body string) {
	t.Helper()

	request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader("10"))
	if err != nil {
		t.Fatal(err)
	}

	if key != "" {
		request.Header.Set(idempotencyHeader, key)
	}

	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()

	content, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}

	return response.StatusCode, string(content)
}
