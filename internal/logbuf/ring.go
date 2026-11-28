package logbuf

import (
	"bytes"
	"regexp"
	"strings"
	"sync"
	"time"
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

// Entry is one structured log line emitted by a connection or supervisor.
type Entry struct {
	Seq   uint64    `json:"seq"`
	At    time.Time `json:"at"`
	Level string    `json:"level"`
	Text  string    `json:"text"`
}

// Ring stores bounded redacted log lines and fans out live lines to subscribers.
type Ring struct {
	mu      sync.Mutex
	cap     int
	entries []Entry
	seq     uint64
	partial bytes.Buffer
	secrets []string
	subs    map[chan Entry]struct{}
}

func New(capacity int) *Ring {
	if capacity <= 0 {
		capacity = 1000
	}
	return &Ring{
		cap:     capacity,
		entries: make([]Entry, 0, capacity),
		subs:    make(map[chan Entry]struct{}),
	}
}

func (r *Ring) SetSecrets(secrets []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	clean := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if len(s) >= 4 {
			clean = append(clean, s)
		}
	}
	r.secrets = clean
}

// Write implements io.Writer so child stdout/stderr can stream directly into Ring.
func (r *Ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, b := range p {
		if b == '\n' {
			r.pushLocked(r.partial.String())
			r.partial.Reset()
		} else if b != '\r' {
			if r.partial.Len() < 4096 {
				r.partial.WriteByte(b)
			}
		}
	}
	return len(p), nil
}

// Append writes a single formatted manager/watchdog log entry.
func (r *Ring) Append(level, msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pushWithLevelLocked(level, msg)
}

func (r *Ring) pushLocked(raw string) {
	line := strings.TrimSpace(ansiEscapeRe.ReplaceAllString(raw, ""))
	if line == "" {
		return
	}
	r.pushWithLevelLocked(inferLevel(line), line)
}

func (r *Ring) pushWithLevelLocked(level, line string) {
	redacted := line
	for _, s := range r.secrets {
		redacted = strings.ReplaceAll(redacted, s, "***")
	}
	r.seq++
	entry := Entry{
		Seq:   r.seq,
		At:    time.Now(),
		Level: level,
		Text:  redacted,
	}
	if len(r.entries) >= r.cap {
		copy(r.entries, r.entries[1:])
		r.entries[len(r.entries)-1] = entry
	} else {
		r.entries = append(r.entries, entry)
	}
	for ch := range r.subs {
		select {
		case ch <- entry:
		default:
			// Slow subscriber drops oldest unread frame rather than blocking child output.
		}
	}
}

func (r *Ring) Snapshot(limit int) []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.entries)
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]Entry, limit)
	copy(out, r.entries[n-limit:])
	return out
}

func (r *Ring) Clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = r.entries[:0]
}

func (r *Ring) Subscribe() (<-chan Entry, func()) {
	ch := make(chan Entry, 64)
	r.mu.Lock()
	r.subs[ch] = struct{}{}
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		delete(r.subs, ch)
		close(ch)
		r.mu.Unlock()
	}
}

func inferLevel(line string) string {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "[error]") || strings.Contains(lower, " error ") || strings.Contains(lower, "fatal") || strings.Contains(lower, "failed"):
		return "error"
	case strings.Contains(lower, "[warn]") || strings.Contains(lower, " warn ") || strings.Contains(lower, "timeout") || strings.Contains(lower, "retry"):
		return "warn"
	default:
		return "info"
	}
}
