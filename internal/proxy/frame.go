package proxy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5/pgproto3"
)

const (
	lengthSize        = 4
	headerSize        = 1 + lengthSize
	maxStartupSize    = 10_000
	maxFrameSize      = 1 << 30
	cancelRequestCode = 80877102
	sslRequestCode    = 80877103
	gssRequestCode    = 80877104
)

var errMalformedFrame = errors.New("malformed PostgreSQL message")

// frame is one protocol message, kept byte for byte so that relaying it never changes what the other side sees.
type frame []byte

func (f frame) kind() byte {
	return f[0]
}

func (f frame) body() []byte {
	return f[headerSize:]
}

func readFrame(reader io.Reader) (frame, error) {
	var header [headerSize]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}

	length := binary.BigEndian.Uint32(header[1:])
	if length < lengthSize || length > maxFrameSize {
		return nil, fmt.Errorf("%w: length %d", errMalformedFrame, length)
	}

	message := make(frame, 1+int(length))
	copy(message, header[:])

	if _, err := io.ReadFull(reader, message[headerSize:]); err != nil {
		return nil, err
	}

	return message, nil
}

// startupPacket is the untyped first message of a connection.
type startupPacket []byte

func (p startupPacket) code() uint32 {
	return binary.BigEndian.Uint32(p[lengthSize:])
}

func readStartupPacket(reader io.Reader) (startupPacket, error) {
	var header [lengthSize]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}

	length := binary.BigEndian.Uint32(header[:])
	if length < 2*lengthSize || length > maxStartupSize {
		return nil, fmt.Errorf("%w: startup length %d", errMalformedFrame, length)
	}

	packet := make(startupPacket, length)
	copy(packet, header[:])

	if _, err := io.ReadFull(reader, packet[lengthSize:]); err != nil {
		return nil, err
	}

	return packet, nil
}

func decodeStartup(packet startupPacket) (*pgproto3.StartupMessage, error) {
	var startup pgproto3.StartupMessage
	if err := startup.Decode(packet[lengthSize:]); err != nil {
		return nil, fmt.Errorf("decode startup message: %w", err)
	}

	return &startup, nil
}
