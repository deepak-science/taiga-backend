package testsupport

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"testing"

	"gitea.deepak.science/deepak/taiga/internal/audit"
)

// AuditLog is the audit lines written while a test captured them.
type AuditLog struct {
	mu    sync.Mutex
	lines []string
}

// Lines are the lines as written, `audit: {...}`.
func (a *AuditLog) Lines() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.lines...)
}

// Events decodes each line, failing the test on one that isn't the prefix and a JSON object of an Event's fields alone.
func (a *AuditLog) Events(t *testing.T) []audit.Event {
	t.Helper()
	var out []audit.Event
	for _, line := range a.Lines() {
		body, ok := strings.CutPrefix(line, "audit: ")
		if !ok {
			t.Fatalf("audit line without its prefix: %q", line)
		}
		dec := json.NewDecoder(strings.NewReader(body))
		dec.DisallowUnknownFields()
		var e audit.Event
		if err := dec.Decode(&e); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

// Find is the events named event, in order.
func (a *AuditLog) Find(t *testing.T, event string) []audit.Event {
	t.Helper()
	var out []audit.Event
	for _, e := range a.Events(t) {
		if e.Event == event {
			out = append(out, e)
		}
	}
	return out
}

// CaptureAudit records the audit lines written until the test ends, still sending each on to the log, so CaptureLogs sees them too.
// The sink is process-wide, so a test that uses it can't run in parallel with one that writes audit lines.
func CaptureAudit(t *testing.T) *AuditLog {
	t.Helper()
	a := &AuditLog{}
	restore := audit.SetSink(func(line string) {
		a.mu.Lock()
		a.lines = append(a.lines, line)
		a.mu.Unlock()
		log.Print(line)
	})
	t.Cleanup(restore)
	return a
}
