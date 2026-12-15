package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// azureRoute is the Azure OpenAI chat path. Cursor's Azure setting uses it and
// sends plain chat completions, Agent mode included.
const azureRoute = "/openai/deployments/{deployment}/chat/completions"

// handleAzureChat serves an Azure-style request: the deployment in the path
// names the model (a strategy, agent profile or model ID) and replaces
// whatever the body says.
func (s *Server) handleAzureChat(w http.ResponseWriter, r *http.Request) {
	var raw map[string]any
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)).Decode(&raw)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "request body too large")
		return
	}
	if err != nil || raw == nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body is not valid JSON")
		return
	}
	raw["model"] = r.PathValue("deployment")
	body, err := json.Marshal(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body is not valid JSON")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	s.handleChatCompletions(w, r)
}
