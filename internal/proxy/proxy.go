// Package proxy sits between an app and PostgreSQL, relays every byte, and knows the instant each commit lands.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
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

// Entrance is where one process connects. Every process gets its own, so that each commit is known to come from it.
type Entrance struct {
	Process string
	Address string
}

// Proxy accepts PostgreSQL connections on behalf of a disposable copy of one database.
type Proxy struct {
	listeners      []net.Listener
	upstream       string
	sourceDatabase string
	sessions       sync.WaitGroup

	mu       sync.Mutex
	stage    *Stage
	backends map[string]map[uint32]bool
}

// Listen opens a proxy for sourceDatabase on the PostgreSQL server at upstream, with one entrance per process.
func Listen(entrances []Entrance, upstream, sourceDatabase string) (*Proxy, error) {
	opened := &Proxy{upstream: upstream, sourceDatabase: sourceDatabase, backends: map[string]map[uint32]bool{}}

	for _, entrance := range entrances {
		listener, err := net.Listen("tcp", entrance.Address)
		if err != nil {
			return nil, errors.Join(
				fmt.Errorf("listen for database connections from %s: %w", entrance.Process, err),
				opened.Close(),
			)
		}

		opened.listeners = append(opened.listeners, listener)
		opened.sessions.Go(func() { opened.acceptConnections(listener, entrance.Process) })
	}

	return opened, nil
}

// SetStage sends every new connection to the given stage.
func (p *Proxy) SetStage(stage Stage) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.stage = &stage
	clear(p.backends)
}

// Backends returns the PostgreSQL process ids of every connection a process has made since the stage was set.
func (p *Proxy) Backends(process string) []uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Sorted(maps.Keys(p.backends[process]))
}

// Close stops accepting connections. Open sessions end when either side hangs up.
func (p *Proxy) Close() error {
	p.mu.Lock()
	p.stage = nil
	p.mu.Unlock()

	var problems []error

	for _, listener := range p.listeners {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			problems = append(problems, fmt.Errorf("close proxy: %w", err))
		}
	}

	p.sessions.Wait()

	return errors.Join(problems...)
}

func (p *Proxy) acceptConnections(listener net.Listener, process string) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}

		stage := p.currentStage()
		if stage == nil || stage.Timeline.IsSevered(process) {
			_ = client.Close()
			continue
		}

		p.sessions.Go(func() {
			p.serveClient(client, process, *stage)
		})
	}
}

func (p *Proxy) currentStage() *Stage {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.stage
}

func (p *Proxy) rememberBackend(process string, backend uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.backends[process] == nil {
		p.backends[process] = map[uint32]bool{}
	}

	p.backends[process][backend] = true
}
