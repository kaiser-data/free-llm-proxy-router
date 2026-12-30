package proxy

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

// errorLogMaxBytes caps errors.jsonl. When a write would pass it, the file is
// renamed to <path>.1 (replacing the previous one) and a new file is started,
// so the log never holds more than about twice this on a small SD card.
const errorLogMaxBytes = 5 << 20

// errorLogMessageMax is how much of the provider's error body each line keeps.
// Enough for the JSON error object; a provider that echoes the prompt back
// does not fill the file with it.
const errorLogMessageMax = 500

// errorRecord is one line of the error log: one failed upstream call.
type errorRecord struct {
	Time     string `json:"time"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Status   int    `json:"status,omitempty"` // 0 when the call got no HTTP response
	Reason   string `json:"reason"`
	// Always written, also when 0 or false: lines of older versions lack them.
	EstPromptTokens int    `json:"est_prompt_tokens"` // message text only, see estimateTokens
	HadTools        bool   `json:"had_tools"`
	Message         string `json:"message,omitempty"`
}

// errorLog appends failed upstream calls to a JSONL file (proxy.error_log).
// A nil *errorLog is valid and logs nothing, so the success path pays nothing
// when the option is off.
type errorLog struct {
	path string
	mu   sync.Mutex
	f    *os.File
	size int64
}

// openErrorLog opens path for appending. An empty path turns the log off.
func openErrorLog(path string) (*errorLog, error) {
	if path == "" {
		return nil, nil
	}
	l := &errorLog{path: config.ExpandHome(path)}
	if err := l.open(); err != nil {
		return nil, fmt.Errorf("proxy.error_log: %w", err)
	}
	return l, nil
}

func (l *errorLog) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return nil
}

// record writes one line about a call that sent body. Write errors go to the
// normal log and never fail the request.
func (l *errorLog) record(providerID, modelID string, body map[string]any, estTokens int, resp *Response, callErr error, reason string) {
	if l == nil {
		return
	}
	rec := errorRecord{
		Time:     time.Now().UTC().Format(time.RFC3339),
		Provider: providerID,
		Model:    modelID,
		Reason:   reason,

		EstPromptTokens: estTokens,
		HadTools:        hasTools(body),
	}
	switch {
	case callErr != nil:
		rec.Message = callErr.Error()
	case resp != nil:
		rec.Status = resp.StatusCode
		rec.Message = strings.Join(strings.Fields(string(resp.Body)), " ")
	}
	if len(rec.Message) > errorLogMessageMax {
		rec.Message = rec.Message[:errorLogMessageMax] + "…"
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return
	}
	if l.size+int64(len(line)) > errorLogMaxBytes {
		l.rotate()
		if l.f == nil {
			return
		}
	}
	n, err := l.f.Write(line)
	l.size += int64(n)
	if err != nil {
		log.Printf("error log: %v", err)
	}
}

// rotate moves the full file to <path>.1 and starts a new one. Caller holds mu.
func (l *errorLog) rotate() {
	l.f.Close()
	l.f = nil
	if err := os.Rename(l.path, l.path+".1"); err != nil {
		log.Printf("error log: rotate: %v", err)
	}
	if err := l.open(); err != nil {
		log.Printf("error log: reopen: %v", err)
	}
}

// Close closes the file. Safe on nil.
func (l *errorLog) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
