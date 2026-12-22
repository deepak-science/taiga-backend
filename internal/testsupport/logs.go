package testsupport

import (
	"bytes"
	"log"
	"log/slog"
	"sync"
	"testing"
)

// Logs is what the log and slog default loggers wrote while a test captured them.
type Logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *Logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *Logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// CaptureLogs sends the log package's and slog's default output, debug included, to the returned Logs until the test ends.
// Both are process-wide, so a test that uses it can't run in parallel with one that logs.
func CaptureLogs(t *testing.T) *Logs {
	t.Helper()
	logs := &Logs{}
	prevSlog, prevOut, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		slog.SetDefault(prevSlog)
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return logs
}
