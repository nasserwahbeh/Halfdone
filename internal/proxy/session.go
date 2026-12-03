package proxy

import (
	"bufio"
	"fmt"
	"net"
	"sync"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const encryptionRefused = 'N'

// session relays one client connection until either side hangs up or the plug is pulled.
type session struct {
	client       net.Conn
	clientReader *bufio.Reader
	server       net.Conn
	line         *timeline.Timeline
	conversation *conversation
}

func (p *Proxy) serveClient(client net.Conn, stage Stage) {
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
		client:       client,
		clientReader: clientReader,
		server:       server,
		line:         stage.Timeline,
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
	case <-s.line.Frozen():
	}

	_ = s.client.Close()
	_ = s.server.Close()

	directions.Wait()
}

func (s *session) relayRequests() {
	writer := bufio.NewWriter(s.server)

	for {
		message, err := readFrame(s.clientReader)
		if err != nil || s.line.IsFrozen() {
			return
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
	if !hasCommitted {
		return s.line.IsFrozen()
	}

	return s.line.RecordTransaction(committed.statements, committed.strongest == changesRows)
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
		Message:  fmt.Sprintf("halfdone only carries connections to %q, not %q", allowed, requested),
	}

	encoded, err := refusal.Encode(nil)
	if err != nil {
		return
	}

	_, _ = client.Write(encoded)
}
