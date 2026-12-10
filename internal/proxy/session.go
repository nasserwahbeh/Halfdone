package proxy

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const (
	encryptionRefused  = 'N'
	messageBackendKeys = 'K'
	writeCheckTimeout  = 5 * time.Second
)

// session relays one client connection until either side hangs up or its process is cut off.
type session struct {
	proxy        *Proxy
	process      string
	client       net.Conn
	clientReader *bufio.Reader
	server       net.Conn
	line         *timeline.Timeline
	checkWrites  func(ctx context.Context, backend uint32) (hasWritten, isKnown bool)
	severed      <-chan struct{}
	conversation *conversation
	backend      atomic.Uint32
}

func (p *Proxy) serveClient(client net.Conn, process string, stage Stage) {
	defer func() { _ = client.Close() }()

	clientReader := bufio.NewReader(client)

	packet, err := readConnectionRequest(client, clientReader)
	if err != nil {
		return
	}

	if packet.code() == cancelRequestCode {
		p.forwardCancel(packet)
		return
	}

	startup, err := decodeStartup(packet)
	if err != nil {
		return
	}

	if requested := startup.Parameters["database"]; requested != p.sourceDatabase {
		refuseDatabase(client, requested, p.sourceDatabase)
		return
	}

	startup.Parameters["database"] = stage.Database

	encoded, err := startup.Encode(nil)
	if err != nil {
		return
	}

	server, err := net.DialTimeout("tcp", p.upstream, dialTimeout)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()

	if _, err := server.Write(encoded); err != nil {
		return
	}

	opened := &session{
		proxy:        p,
		process:      process,
		client:       client,
		clientReader: clientReader,
		server:       server,
		line:         stage.Timeline,
		checkWrites:  stage.CheckWrites,
		severed:      stage.Timeline.Severed(process),
		conversation: newConversation(),
	}
	opened.relay()
}

// relay runs until one direction stops, then closes both so that the other stops too.
func (s *session) relay() {
	var (
		directions sync.WaitGroup
		hangUp     sync.Once
	)

	hasHungUp := make(chan struct{})

	for _, relayDirection := range []func(){s.relayRequests, s.relayReplies} {
		directions.Go(func() {
			defer hangUp.Do(func() { close(hasHungUp) })
			relayDirection()
		})
	}

	select {
	case <-hasHungUp:
	case <-s.severed:
	}

	_ = s.client.Close()
	_ = s.server.Close()

	directions.Wait()
}

func (s *session) relayRequests() {
	writer := bufio.NewWriter(s.server)

	for {
		message, err := readFrame(s.clientReader)
		if err != nil || s.isSevered() {
			return
		}

		if s.conversation.isCommitAhead(message) {
			s.checkBeforeCommit()
		}

		if err := s.conversation.observeRequest(message); err != nil {
			return
		}

		if _, err := writer.Write(message); err != nil {
			return
		}

		if s.clientReader.Buffered() > 0 {
			continue
		}

		if err := writer.Flush(); err != nil {
			return
		}
	}
}

// relayReplies withholds the end of each exchange until the timeline has seen it, so the app can never learn about a
// commit that the plug is about to be pulled on.
func (s *session) relayReplies() {
	reader := bufio.NewReader(s.server)
	writer := bufio.NewWriter(s.client)

	var held []byte

	for {
		message, err := readFrame(reader)
		if err != nil {
			return
		}

		isHolding := len(held) > 0

		switch message.kind() {
		case messageCommandComplete:
			canHold, err := s.conversation.observeCompletion(message)
			if err != nil {
				return
			}

			isHolding = isHolding || canHold
		case messageErrorResponse:
			s.conversation.observeError()
		case messageBackendKeys:
			s.rememberBackend(message.body())
		case messageReadyForQuery:
			if s.hasPulledPlug(message.body()[0]) {
				return
			}

			if _, err := writer.Write(held); err != nil {
				return
			}

			held = held[:0]
			isHolding = false
		}

		if isHolding {
			held = append(held, message...)
			continue
		}

		if _, err := writer.Write(message); err != nil {
			return
		}

		if reader.Buffered() > 0 {
			continue
		}

		if err := writer.Flush(); err != nil {
			return
		}
	}
}

func (s *session) hasPulledPlug(status byte) bool {
	committed, hasCommitted := s.conversation.finishExchange(status)
	if !hasCommitted || (committed.isChecked && !committed.hasWritten) {
		return s.isSevered()
	}

	isKnownWrite := committed.strongest == changesRows || committed.isChecked

	return s.line.RecordTransaction(s.process, committed.statements, isKnownWrite)
}

// checkBeforeCommit asks PostgreSQL whether the transaction has written anything while the COMMIT is still held back,
// which tells a SELECT that wrote apart from one that did not, even while other processes are busy writing.
func (s *session) checkBeforeCommit() {
	backend := s.backend.Load()
	if s.checkWrites == nil || backend == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), writeCheckTimeout)
	defer cancel()

	if hasWritten, isKnown := s.checkWrites(ctx, backend); isKnown {
		s.conversation.noteWriteCheck(hasWritten)
	}
}

func (s *session) isSevered() bool {
	select {
	case <-s.severed:
		return true
	default:
		return false
	}
}

// rememberBackend notes the server process behind this connection, so that its end can be awaited later.
func (s *session) rememberBackend(body []byte) {
	if len(body) < 4 {
		return
	}

	backend := binary.BigEndian.Uint32(body[:4])
	s.backend.Store(backend)
	s.proxy.rememberBackend(s.process, backend)
}

func (p *Proxy) forwardCancel(packet startupPacket) {
	server, err := net.DialTimeout("tcp", p.upstream, dialTimeout)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()

	_, _ = server.Write(packet)
}

// readConnectionRequest declines encryption, which a proxy on the same machine cannot offer, and returns what follows.
func readConnectionRequest(client net.Conn, reader *bufio.Reader) (startupPacket, error) {
	for {
		packet, err := readStartupPacket(reader)
		if err != nil {
			return nil, err
		}

		if packet.code() != sslRequestCode && packet.code() != gssRequestCode {
			return packet, nil
		}

		if _, err := client.Write([]byte{encryptionRefused}); err != nil {
			return nil, fmt.Errorf("refuse encryption: %w", err)
		}
	}
}

func refuseDatabase(client net.Conn, requested, allowed string) {
	refusal := pgproto3.ErrorResponse{
		Severity: "FATAL",
		Code:     "3D000",
		Message:  fmt.Sprintf("Halfdone only carries connections to %q, not %q", allowed, requested),
	}

	encoded, err := refusal.Encode(nil)
	if err != nil {
		return
	}

	_, _ = client.Write(encoded)
}
