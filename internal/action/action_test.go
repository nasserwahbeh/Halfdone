package action

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeliverSendsTheWholeRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		_, _ = io.WriteString(writer, request.Method+" "+request.Header.Get("X-Event")+"\n  "+string(body))
	}))
	t.Cleanup(server.Close)

	delivered := Action{Request: &Request{
		Method: http.MethodPut, URL: server.URL, Headers: map[string]string{"X-Event": "paid"}, Body: "10",
	}}

	if answer, err := delivered.Deliver(t.Context()); err != nil || answer != "200 OK PUT paid 10" {
		t.Errorf("got %q, %v", answer, err)
	}
}

func TestRedeliverStopsOnceAccepted(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 {
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)

	retried := Action{Request: &Request{Method: http.MethodPost, URL: server.URL}}

	if answer, err := retried.Redeliver(t.Context()); err != nil || answer != "200 OK" || attempts != 2 {
		t.Errorf("got %q, %v after %d attempts", answer, err, attempts)
	}
}

func TestRedeliverGivesUp(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		attempts++
		http.Error(writer, "already handled", http.StatusConflict)
	}))
	t.Cleanup(server.Close)

	rejected := Action{Request: &Request{Method: http.MethodPost, URL: server.URL}}

	answer, err := rejected.Redeliver(t.Context())
	if !errors.Is(err, ErrRejected) || answer != "409 Conflict already handled" || attempts != redeliveries {
		t.Errorf("got %q, %v after %d attempts", answer, err, attempts)
	}
}

func TestDeliverCommand(t *testing.T) {
	if answer, err := (Action{Command: []string{"go", "env", "GOVERSION"}}).Deliver(t.Context()); err != nil ||
		!strings.HasPrefix(answer, "go1.") {
		t.Errorf("got %q, %v", answer, err)
	}

	if _, err := (Action{Command: []string{"go", "no-such-command"}}).Deliver(t.Context()); !errors.Is(err, ErrRejected) {
		t.Errorf("got %v", err)
	}
}
