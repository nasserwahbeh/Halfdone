package app

import "sync"

const tailSize = 4096

// tail keeps the last few kilobytes written to it.
type tail struct {
	mu   sync.Mutex
	text []byte
}

func (t *tail) Write(chunk []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.text = append(t.text, chunk...)
	if overflow := len(t.text) - tailSize; overflow > 0 {
		t.text = append([]byte(nil), t.text[overflow:]...)
	}

	return len(chunk), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	return string(t.text)
}
