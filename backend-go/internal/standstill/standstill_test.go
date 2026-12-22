package standstill

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const limit = 300 * time.Millisecond

// send posts the body, whose reads are the progress, and reads the answer.
func send(t *testing.T, body io.Reader, handler http.HandlerFunc) (string, error) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, watch, stop := Start(t.Context(), limit)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, watch.Reader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", watch.Err(err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(watch.Reader(resp.Body))
	return string(answer), watch.Err(err)
}

// slowly gives one byte at a time.
type slowly struct {
	left int
	wait time.Duration
}

func (s *slowly) Read(p []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	time.Sleep(s.wait)
	s.left--
	p[0] = 'x'
	return 1, nil
}

func TestASlowButSteadyRequestIsNotCutOff(t *testing.T) {
	t.Parallel()
	began := time.Now()
	// Sending takes twice the limit, and so does the answer
	answer, err := send(t, &slowly{12, limit / 6}, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		for range 12 {
			_, _ = w.Write([]byte("y"))
			w.(http.Flusher).Flush()
			time.Sleep(limit / 6)
		}
	})
	if err != nil || answer != "yyyyyyyyyyyy" {
		t.Errorf("%q, %v", answer, err)
	}
	if took := time.Since(began); took < 2*limit {
		t.Errorf("took only %v, so nothing was tested", took)
	}
}

func TestASilentServiceIsGivenUp(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]string{"before the answer": "", "within the answer": "y"} {
		release := make(chan struct{})
		_, err := send(t, bytes.NewReader([]byte("x")), func(w http.ResponseWriter, r *http.Request) {
			// The server notices that the client has left only once the body is read
			_, _ = io.Copy(io.Discard, r.Body)
			if start != "" {
				_, _ = w.Write([]byte(start))
				w.(http.Flusher).Flush()
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		})
		close(release)
		var timeout interface{ Timeout() bool }
		if !errors.Is(err, ErrTimeout) || !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheCallersOwnEndIsNoTimeout(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	_, watch, stop := Start(parent, time.Hour)
	defer stop()
	cancel()
	if err := watch.Err(context.Canceled); !errors.Is(err, context.Canceled) || errors.Is(err, ErrTimeout) {
		t.Error(err)
	}
}
