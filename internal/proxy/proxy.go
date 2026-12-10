// Package proxy sits between an app and PostgreSQL, relays every byte, and knows the instant each commit lands.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const dialTimeout = 10 * time.Second

// Stage is the database that connections are sent to and the timeline that watches them.
type Stage struct {
	Database string
	Timeline *timeline.Timeline
	// CheckWrites asks PostgreSQL whether the open transaction of a server process has written anything. isKnown is
	// false when it cannot tell.
	CheckWrites func(ctx context.Context, backend uint32) (hasWritten, isKnown bool)
}

// Proxy accepts PostgreSQL connections on behalf of a disposable copy of one database.
type Proxy struct {
	listener       net.Listener
	upstream       string
	sourceDatabase string
	sessions       sync.WaitGroup

	mu    sync.Mutex
	stage *Stage
}

// Listen opens a proxy for sourceDatabase on the PostgreSQL server at upstream.
func Listen(address, upstream, sourceDatabase string) (*Proxy, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen for database connections: %w", err)
	}

	opened := &Proxy{listener: listener, upstream: upstream, sourceDatabase: sourceDatabase}

	opened.sessions.Go(opened.acceptConnections)

	return opened, nil
}

// SetStage sends every new connection to the given stage.
func (p *Proxy) SetStage(stage Stage) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.stage = &stage
}

// Close stops accepting connections. Open sessions end when either side hangs up.
func (p *Proxy) Close() error {
	p.mu.Lock()
	p.stage = nil
	p.mu.Unlock()

	err := p.listener.Close()
	p.sessions.Wait()

	if err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("close proxy: %w", err)
	}

	return nil
}

func (p *Proxy) acceptConnections() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}

		stage := p.currentStage()
		if stage == nil || stage.Timeline.IsFrozen() {
			_ = client.Close()
			continue
		}

		p.sessions.Go(func() {
			p.serveClient(client, *stage)
		})
	}
}

func (p *Proxy) currentStage() *Stage {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.stage
}
