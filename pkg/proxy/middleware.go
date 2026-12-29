package proxy

import (
	"crypto/subtle"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

// authMiddleware checks the optional proxy auth token.
// If no token is configured, all requests pass through.
// API keys from upstream providers are NEVER logged.
func authMiddleware(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenMatches(r.Header.Get("Authorization"), token) {
			next.ServeHTTP(w, r)
			return
		}
		writeError(w, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "invalid or missing proxy auth token")
	})
}

// tokenMatches reports whether an Authorization header carries the token,
// with or without "Bearer ". The comparison takes the same time wherever the
// first wrong byte is, so response times do not tell how much of a guess was
// right. (A different length still shows.)
func tokenMatches(header, token string) bool {
	want := []byte(token)
	ok := subtle.ConstantTimeCompare([]byte(header), want)
	if rest, found := strings.CutPrefix(header, "Bearer "); found {
		ok |= subtle.ConstantTimeCompare([]byte(rest), want)
	}
	return ok == 1
}

// loggingMiddleware logs request method, path, status, duration and, for a
// chat answer, the model that gave it (X-Used-Model).
// It does NOT log Authorization headers, request bodies, or API keys.
func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &responseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		model := ""
		if m := w.Header().Get("X-Used-Model"); m != "" {
			model = fmt.Sprintf(" model=%q", m) // quoted: the provider chose the name
		}
		// EscapedPath, not Path: a decoded %0A in the path would start a new
		// line and let a client write log lines of its own.
		log.Printf("%s %s %d %v%s", r.Method, r.URL.EscapedPath(), rw.status, time.Since(start), model)
	})
}

// recoveryMiddleware catches panics and returns a 500.
func recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panic: %v", rec)
				writeError(w, http.StatusInternalServerError, "server_error", "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// responseWriter wraps http.ResponseWriter to capture the status code.
type responseWriter struct {
	http.ResponseWriter
	status int
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.status = code
	rw.ResponseWriter.WriteHeader(code)
}

// Flush lets streaming handlers push SSE chunks through the wrapper.
func (rw *responseWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap exposes the underlying writer to http.ResponseController.
func (rw *responseWriter) Unwrap() http.ResponseWriter { return rw.ResponseWriter }
