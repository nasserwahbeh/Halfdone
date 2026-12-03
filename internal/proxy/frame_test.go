package proxy

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestReadFrameKeepsEveryByte(t *testing.T) {
	stream := []byte{'Q', 0, 0, 0, 7, 'h', 'i', 0, 'S', 0, 0, 0, 4}
	reader := bytes.NewReader(stream)

	first, err := readFrame(reader)
	if err != nil || !bytes.Equal(first, stream[:8]) {
		t.Fatalf("first frame is %v, %v", first, err)
	}

	second, err := readFrame(reader)
	if err != nil || second.kind() != 'S' || len(second.body()) != 0 {
		t.Fatalf("second frame is %v, %v", second, err)
	}

	if _, err := readFrame(reader); !errors.Is(err, io.EOF) {
		t.Errorf("end of stream gave %v", err)
	}
}

func TestReadersRejectImpossibleLengths(t *testing.T) {
	if _, err := readFrame(bytes.NewReader([]byte{'Q', 0, 0, 0, 3})); !errors.Is(err, errMalformedFrame) {
		t.Errorf("short frame gave %v", err)
	}

	if _, err := readFrame(bytes.NewReader([]byte{'Q', 0xff, 0xff, 0xff, 0xff})); !errors.Is(err, errMalformedFrame) {
		t.Errorf("huge frame gave %v", err)
	}

	if _, err := readStartupPacket(bytes.NewReader([]byte{0, 0, 0, 4})); !errors.Is(err, errMalformedFrame) {
		t.Errorf("short startup gave %v", err)
	}
}
