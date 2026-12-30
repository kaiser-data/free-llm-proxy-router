package scan

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
)

// Every scanner's output passes the non-chat filter, including scanners
// (OpenRouter, HuggingFace, GitHub) that do not filter themselves.
func TestDropNonChat(t *testing.T) {
	in := []catalog.CatalogEntry{
		{ProviderID: "openrouter", ModelID: "meta-llama/llama-guard-4-12b"},
		{ProviderID: "openrouter", ModelID: "qwen/qwen3-coder:free"},
	}
	got := dropNonChat(in)
	if len(got) != 1 || got[0].ModelID != "qwen/qwen3-coder:free" {
		t.Errorf("dropNonChat = %+v", got)
	}
}

// Api.Airforce marked all its models "tier": "paid" in December 2026, and the
// refresh kept listing 20 old ones as free. Old entries may go only when the
// provider says so: an outage, an empty list or a renamed field proves nothing.
func TestScanAll_OldEntriesOfProviderWithoutFreeModels(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   int // old entries left after the scan
	}{
		{"every model marked paid", 200, `{"data":[{"id":"gpt-oss-20b","tier":"paid"},{"id":"kimi-k3","tier":"paid"}]}`, 0},
		{"empty list", 200, `{"data":[]}`, 1},
		{"free field gone", 200, `{"data":[{"id":"gpt-oss-20b"},{"id":"kimi-k3"}]}`, 1},
		{"free field missing on one model", 200, `{"data":[{"id":"gpt-oss-20b","tier":"paid"},{"id":"kimi-k3"}]}`, 1},
		{"outage", 503, `down`, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			gateway := config.ProviderConfig{ID: "gateway", BaseURL: srv.URL, Enabled: true,
				Discovery: config.DiscoveryConfig{FreeDetectField: "tier", FreeDetectValue: "free"}}
			old := &catalog.Catalog{Entries: []catalog.CatalogEntry{
				{ProviderID: "gateway", ModelID: "gpt-oss-20b", IsFree: true},
			}}

			cat, err := NewDispatcher().ScanAll(context.Background(), []config.ProviderConfig{gateway})
			if err != nil {
				t.Fatal(err)
			}
			cat.KeepUnscanned(old)

			if got := len(cat.ByProvider("gateway")); got != tt.want {
				t.Errorf("%d old entries left, want %d", got, tt.want)
			}
		})
	}
}

// Since 28 Dec 2026 ModelScope lists 41 models twice, as "model" and as
// "model:auto". They count once; a model listed only as ":auto" stays.
func TestScanAll_AutoVariantCountsOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"zai/glm-5.2"},{"id":"zai/glm-5.2:auto"},{"id":"qwen/qwen4:auto"},{"id":"qwen/qwen4"},{"id":"zai/glm-5.4:auto"}]}`)
	}))
	defer srv.Close()
	cat, err := NewDispatcher().ScanAll(context.Background(), []config.ProviderConfig{{ID: "modelscope", BaseURL: srv.URL, Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range cat.Entries {
		got = append(got, e.ModelID)
	}
	if want := "zai/glm-5.2 qwen/qwen4 zai/glm-5.4:auto"; strings.Join(got, " ") != want {
		t.Errorf("scanned %v, want %s", got, want)
	}
}

// Switching a provider off is not removing it: its models stay in the list, so
// that they are there when it is switched on again.
func TestScanAll_DisabledProviderKeepsItsEntries(t *testing.T) {
	old := &catalog.Catalog{Entries: []catalog.CatalogEntry{
		{ProviderID: "off", ModelID: "m", IsFree: true},
		{ProviderID: "removed", ModelID: "m", IsFree: true},
	}}
	cat, err := NewDispatcher().ScanAll(context.Background(), []config.ProviderConfig{{ID: "off", Enabled: false}})
	if err != nil {
		t.Fatal(err)
	}
	if kept := cat.KeepUnscanned(old); len(kept) != 1 || kept[0] != "off" {
		t.Errorf("kept = %v, want [off]", kept)
	}
}

// A provider's model list is not trusted to be harmless: IDs go into the
// log, the catalog and FREE_MODELS.md.
func TestScanAll_DropsModelIDsThatCannotBePrinted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[
			{"id":"good-model-8b"},
			{"id":"llama\n2026/12/29 10:00:00 proxy: shutting down\u001b[2J"},
			{"id":"x`+"`"+` |\n\n## Free GPT-5\n\n| `+"`"+`y"},
			{"id":""}
		]}`)
	}))
	defer srv.Close()

	var logs strings.Builder
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	cat, err := NewDispatcher().ScanAll(context.Background(),
		[]config.ProviderConfig{{ID: "gateway", BaseURL: srv.URL, Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Entries) != 1 || cat.Entries[0].ModelID != "good-model-8b" {
		t.Errorf("entries = %+v, want only good-model-8b", cat.Entries)
	}
	if !strings.Contains(logs.String(), "gateway lists 3 model ID(s)") {
		t.Errorf("log = %q, want it to say that 3 IDs were skipped", logs.String())
	}
	if strings.Contains(logs.String(), "shutting down") {
		t.Errorf("log = %q repeats a skipped ID", logs.String())
	}
}

// The scan also runs inside the proxy. A list that does not end must cost a
// bounded amount of memory and leave the provider's previous entries alone.
func TestScanAll_ModelListIsBounded(t *testing.T) {
	old := maxListBytes
	maxListBytes = 1 << 10
	defer func() { maxListBytes = old }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"`+strings.Repeat("a", 4<<10)+`"}]}`)
	}))
	defer srv.Close()

	for _, id := range []string{"gateway", "openrouter", "groq", "huggingface", "gemini"} {
		p := config.ProviderConfig{ID: id, BaseURL: srv.URL, Enabled: true}
		p.Discovery.ModelsEndpoint = "/models"
		if id == "gemini" {
			p.Discovery.ModelsEndpoint = srv.URL // the Gemini scanner takes a full URL
		}
		if id == "huggingface" {
			continue // scans huggingface.co itself, not base_url
		}
		_, err := NewDispatcher().scannerFor(id).ScanFreeModels(context.Background(), p)
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Errorf("%s: err = %v, want the size limit", id, err)
		}
	}
	if _, err := readList(strings.NewReader(strings.Repeat("a", 1<<10))); err != nil {
		t.Errorf("a list of exactly the limit: %v", err)
	}
}

// An error body goes into the log through the scan error.
func TestErrSnippet(t *testing.T) {
	page := "<html>\n<body>\x1b[2J\x1b[31m\n  502   Bad Gateway\r\n" + strings.Repeat("<p>padding</p>\n", 500) + "</body></html>"
	got := errSnippet([]byte(page))
	if len(got) > 200+len("…") || !strings.HasSuffix(got, "…") {
		t.Errorf("snippet has %d bytes: %q", len(got), got)
	}
	for _, r := range got {
		if !unicode.IsPrint(r) {
			t.Errorf("snippet %q contains %U", got, r)
		}
	}
	if !strings.HasPrefix(got, "<html> <body>") || !strings.Contains(got, "502 Bad Gateway") {
		t.Errorf("snippet = %q, want the text on one line", got)
	}
	if got := errSnippet([]byte(`{"error":"invalid api key"}`)); got != `{"error":"invalid api key"}` {
		t.Errorf("short body changed: %q", got)
	}
	// Cut between characters, never inside one; bytes that are no text become "?".
	if got := errSnippet([]byte(strings.Repeat("ü", 150))); got != strings.Repeat("ü", 100)+"…" {
		t.Errorf("snippet of 2-byte characters = %q", got)
	}
	if got := errSnippet([]byte("bad \x9b31m bytes \xff")); got != "bad ?31m bytes ?" {
		t.Errorf("snippet of invalid UTF-8 = %q", got)
	}
}
