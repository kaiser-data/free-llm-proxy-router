package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaiser-data/free-llm-proxy-router/pkg/catalog"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/config"
	"github.com/kaiser-data/free-llm-proxy-router/pkg/strategy"
)

// answers is a healthy provider whose completion names model.
func answers(model string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		fmt.Fprintf(w, `{"model":%q,"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`, model)
	}
}

// flakyNet is a network in which addresses can become unreachable. New
// connections then fail as on a board that lost its Wi-Fi.
type flakyNet struct {
	down   atomic.Bool // nothing is reachable
	mu     sync.Mutex
	dials  map[string]int  // connection attempts per host:port
	broken map[string]bool // unreachable even while the network is up
}

func (n *flakyNet) client() *http.Client {
	var d net.Dialer
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true, // every call needs the network
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			n.mu.Lock()
			if n.dials == nil {
				n.dials = map[string]int{}
			}
			n.dials[addr]++
			broken := n.broken[addr]
			n.mu.Unlock()
			if broken || n.down.Load() {
				return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("network is unreachable")}
			}
			return d.DialContext(ctx, network, addr)
		},
	}}
}

func (n *flakyNet) dialed(addr string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.dials[addr]
}

func hostPort(url string) string { return strings.TrimPrefix(url, "http://") }

// Once the network is back, the best model answers the very next request.
// Blaming the models for the outage kept them away for five minutes.
func TestOutage_BestModelAnswersRightAfterIt(t *testing.T) {
	alpha, beta := httptest.NewServer(answers("alpha")), httptest.NewServer(answers("beta"))
	defer alpha.Close()
	defer beta.Close()
	fc := twoProviderChain(alpha.URL, beta.URL)
	fc.Stream = false
	var network flakyNet
	fc.HTTPClient = network.client()

	network.down.Store(true)
	for range 6 { // enough failures to also mark a provider as unreliable
		if _, err := fc.Execute(context.Background(), hiReq()); err == nil {
			t.Fatal("got an answer without a network")
		}
	}
	network.down.Store(false)

	resp, err := fc.Execute(context.Background(), hiReq())
	if err != nil {
		t.Fatalf("the network is back, but the request failed: %v", err)
	}
	if resp.UsedModel != "alpha" {
		t.Errorf("answered by %q, want the best-ranked alpha", resp.UsedModel)
	}
	unknown := fc.ReliabilityTracker.SuccessRate("never-called")
	for _, p := range []string{"alpha", "beta"} {
		if rate := fc.ReliabilityTracker.SuccessRate(p); rate < unknown {
			t.Errorf("the outage lowered the reliability of %s to %.2f", p, rate)
		}
	}
}

// In a real outage an open connection does not fail, it goes silent. That is
// no evidence against the model either while nothing else can be reached.
func TestOutage_SilentConnectionIsNotHeldAgainstTheModel(t *testing.T) {
	var silent atomic.Bool
	alpha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if silent.Load() {
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		answers("alpha")(w, r)
	}))
	defer alpha.Close()
	beta := httptest.NewServer(answers("beta"))
	defer beta.Close()
	fc := twoProviderChain(alpha.URL, beta.URL)
	fc.Stream = false
	fc.Cfg.Providers[0].Timeout = "250ms"
	network := flakyNet{broken: map[string]bool{hostPort(beta.URL): true}}
	fc.HTTPClient = network.client()

	silent.Store(true)
	if _, err := fc.Execute(context.Background(), hiReq()); err == nil {
		t.Fatal("got an answer during the outage")
	}
	silent.Store(false)
	if resp, err := fc.Execute(context.Background(), hiReq()); err != nil || resp.UsedModel != "alpha" {
		t.Errorf("after the outage: resp=%+v err=%v, want alpha's answer", resp, err)
	}
}

// A provider that cannot be reached while another one answers is down itself.
// All its models share the address, so they are not tried one by one, and it
// rests as a whole, but only briefly.
func TestUnreachableProvider_RestsBrieflyAsAWhole(t *testing.T) {
	alpha, beta := httptest.NewServer(answers("alpha")), httptest.NewServer(answers("beta"))
	defer alpha.Close()
	defer beta.Close()
	fc := twoProviderChain(alpha.URL, beta.URL)
	fc.Stream = false
	fc.Strategy = listStrategy{
		{ProviderID: "alpha", ModelID: "m0"},
		{ProviderID: "alpha", ModelID: "m1"},
		{ProviderID: "alpha", ModelID: "m2"},
		{ProviderID: "beta", ModelID: "m"},
	}
	network := flakyNet{broken: map[string]bool{hostPort(alpha.URL): true}}
	fc.HTTPClient = network.client()

	resp, err := fc.Execute(context.Background(), hiReq())
	if err != nil || resp.UsedModel != "beta" {
		t.Fatalf("resp=%+v err=%v, want beta's answer", resp, err)
	}
	if got := network.dialed(hostPort(alpha.URL)); got != 1 {
		t.Errorf("connected to the unreachable provider %d times, want 1", got)
	}
	until, resting := fc.RateLimiter.CooldownUntil("alpha")
	if left := time.Until(until); !resting || left > time.Minute {
		t.Errorf("alpha resting=%v for %s, want a rest of at most a minute", resting, left.Round(time.Second))
	}
	if fc.RateLimiter.IsOnCooldown("alpha/m0") {
		t.Error("the model was blocked on its own for a provider that could not be reached")
	}
	if fc.ReliabilityTracker.SuccessRate("alpha") >= fc.ReliabilityTracker.SuccessRate("never-called") {
		t.Error("an unreachable provider must lose reliability while others answer")
	}
}

// A firewall or a country can block several providers. They must not use up
// the attempts, or no request ever gets to the one that works.
func TestUnreachableProviders_DoNotUseUpTheAttempts(t *testing.T) {
	good := httptest.NewServer(answers("good"))
	defer good.Close()
	fc, _, _ := newTestChain(good.URL, "good", "m")
	fc.Cfg.Fallback.MaxAttempts = 2
	network := flakyNet{broken: map[string]bool{}}
	var ranked listStrategy
	for i := range 4 {
		id, addr := fmt.Sprintf("blocked%d", i), fmt.Sprintf("127.0.0.1:%d", i+1)
		network.broken[addr] = true
		fc.Cfg.Providers = append(fc.Cfg.Providers, config.ProviderConfig{ID: id, BaseURL: "http://" + addr, Enabled: true})
		ranked = append(ranked, strategy.RankedEntry{ProviderID: id, ModelID: "m"})
	}
	fc.Strategy = append(ranked, strategy.RankedEntry{ProviderID: "good", ModelID: "m"})
	fc.HTTPClient = network.client()

	if resp, err := fc.Execute(context.Background(), hiReq()); err != nil || resp.UsedModel != "good" {
		t.Errorf("resp=%+v err=%v, want the answer of the one provider that is not blocked", resp, err)
	}
}

// Without any sign of an outage a model that never answers is at fault, even
// if it was the only one tried: the next request must not wait for it again.
func TestHungModel_SitsOutWithoutOtherEvidence(t *testing.T) {
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer hung.Close()
	fc, rl, _ := newTestChain(hung.URL, "testprovider", "m")
	fc.Cfg.Providers[0].Timeout = "50ms"
	if _, err := fc.Execute(context.Background(), hiReq()); err == nil {
		t.Fatal("got an answer from a model that hangs")
	}
	if !rl.IsOnCooldown("testprovider/m") {
		t.Error("a hung model must sit out")
	}
}

const pinnedAlpha = `{"model":"alpha/m","messages":[{"role":"user","content":"hi"}]}`

func post(s *Server, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
	return rec
}

// useClient makes the server's upstream calls go through c for one test.
func useClient(t *testing.T, c *http.Client) {
	t.Helper()
	prev := upstreamClient
	upstreamClient = c
	t.Cleanup(func() { upstreamClient = prev })
}

// The same holds for a request that names its model.
func TestOutage_PinnedModelAnswersRightAfterIt(t *testing.T) {
	alpha, beta := httptest.NewServer(answers("alpha")), httptest.NewServer(answers("beta"))
	defer alpha.Close()
	defer beta.Close()
	var network flakyNet
	useClient(t, network.client())
	s := failoverProxy(t, alpha.URL, beta.URL, 5*time.Second, 0)

	network.down.Store(true)
	if rec := post(s, pinnedAlpha); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline: status %d, want 503", rec.Code)
	}
	network.down.Store(false)
	if rec := post(s, pinnedAlpha); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"model":"alpha"`) {
		t.Errorf("after the outage: %d %s, want the pinned model's answer", rec.Code, rec.Body.String())
	}
}

// A pinned model that hangs costs one timeout: the chain that takes over does
// not call it a second time, and it sits out once another provider answers.
func TestPinnedModel_HungIsTriedOnceAndSitsOut(t *testing.T) {
	var calls atomic.Int64
	alpha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer alpha.Close()
	beta := httptest.NewServer(answers("beta"))
	defer beta.Close()
	s := failoverProxy(t, alpha.URL, beta.URL, 300*time.Millisecond, 0)

	if rec := post(s, pinnedAlpha); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"model":"beta"`) {
		t.Fatalf("got %d %s, want beta to take over", rec.Code, rec.Body.String())
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the hung model was called %d times, want 1", n)
	}
	if !s.rateLimiter.IsOnCooldown("alpha/m") {
		t.Error("the hung model must sit out after another provider answered")
	}
}

// OpenRouter gets its models as one list. A pinned model that just hung must
// not be on it, or the request waits for the same model twice.
func TestPinnedOpenRouterModel_HungIsNotAskedAgain(t *testing.T) {
	var asked [][]any
	var mu sync.Mutex
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model  string `json:"model"`
			Models []any  `json:"models"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if len(body.Models) == 0 && body.Model == "hung:free" {
			<-r.Context().Done()
			return
		}
		mu.Lock()
		asked = append(asked, body.Models)
		mu.Unlock()
		answers("spare:free")(w, r)
	}))
	defer or.Close()
	s := failoverProxy(t, or.URL, or.URL, 300*time.Millisecond, 0)
	cfg := *s.config()
	cfg.Providers = []config.ProviderConfig{{ID: "openrouter", BaseURL: or.URL, Enabled: true, Timeout: "300ms"}}
	if err := s.UpdateConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	s.UpdateCatalog(&catalog.Catalog{Entries: []catalog.CatalogEntry{
		{ProviderID: "openrouter", ModelID: "hung:free", IsFree: true, TierType: "free"},
		{ProviderID: "openrouter", ModelID: "spare:free", IsFree: true, TierType: "free"},
	}})

	rec := post(s, `{"model":"hung:free","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s, want the spare model's answer", rec.Code, rec.Body.String())
	}
	if len(asked) != 1 || len(asked[0]) != 1 || asked[0][0] != "spare:free" {
		t.Errorf("OpenRouter was asked for %v, want only spare:free", asked)
	}
}

// Offline, the client is told so, and to come back soon: a client that honours
// Retry-After used to wait five minutes for a network that was back in seconds.
func TestOutage_ClientIsToldToRetrySoon(t *testing.T) {
	var network flakyNet
	network.down.Store(true)
	useClient(t, network.client())
	s := failoverProxy(t, "http://alpha.test", "http://beta.test", 5*time.Second, 0)
	s.rateLimiter.SetCooldown("gamma/m", time.Now().Add(time.Hour)) // an older cooldown says nothing about the network

	rec := post(s, `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("X-Proxy-Exhausted") != "true" {
		t.Fatalf("offline: status %d, headers %v", rec.Code, rec.Header())
	}
	if secs, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || secs > 5 {
		t.Errorf("Retry-After = %q, want at most 5 seconds", rec.Header().Get("Retry-After"))
	}
	if !strings.Contains(rec.Body.String(), "network") {
		t.Errorf("the error does not mention the network: %s", rec.Body.String())
	}
}

// With Wi-Fi but no internet, the name lookup gets no reply. The provider must
// then fail after the connect timeout, not after its own, much longer one.
func TestUpstreamClient_GivesUpWhenNothingReplies(t *testing.T) {
	deadDNS, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer deadDNS.Close()
	prevTimeout, prevResolver := connectTimeout, upstreamResolver
	defer func() { connectTimeout, upstreamResolver = prevTimeout, prevResolver }()
	connectTimeout = 100 * time.Millisecond
	upstreamResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp", deadDNS.LocalAddr().String())
	}}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://provider.test./", nil)
	_, err = newUpstreamClient().Do(req)
	if ctx.Err() != nil {
		t.Fatal("still waiting for the lookup after 2s")
	}
	if !connectFailed(err) {
		t.Errorf("err = %v, want it recognised as a provider that was never reached", err)
	}
	deadDNS.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := deadDNS.ReadFrom(make([]byte, 512)); err != nil {
		t.Error("the dead DNS server was never asked, so this test proves nothing")
	}
}

// The login page of a public Wi-Fi answers in place of every provider, but
// without their certificates: that is the network, not the models.
func TestConnectFailed_WrongCertificate(t *testing.T) {
	loginPage := httptest.NewTLSServer(http.NotFoundHandler())
	loginPage.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshake is the point
	defer loginPage.Close()
	if _, err := newUpstreamClient().Get(loginPage.URL); !connectFailed(err) {
		t.Errorf("err = %v, want it recognised as a provider that was never reached", err)
	}
}

// relay forwards connections to a server. After freeze, the connections open
// at that moment stay open but carry nothing, as after a change of network;
// new ones work.
type relay struct {
	net.Listener
	mu     sync.Mutex
	frozen []*atomic.Bool
}

func startRelay(t *testing.T, backend string) *relay {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{Listener: l}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", backend)
			if err != nil {
				in.Close()
				continue
			}
			frozen := new(atomic.Bool)
			r.mu.Lock()
			r.frozen = append(r.frozen, frozen)
			r.mu.Unlock()
			pipe := func(dst, src net.Conn) {
				defer src.Close()
				buf := make([]byte, 32<<10)
				for {
					n, err := src.Read(buf)
					if err != nil {
						return
					}
					if !frozen.Load() {
						dst.Write(buf[:n])
					}
				}
			}
			go pipe(out, in)
			go pipe(in, out)
		}
	}()
	return r
}

func (r *relay) freeze() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.frozen {
		f.Store(true)
	}
}

// After a change of network the open HTTP/2 connection to a provider is dead,
// but nothing says so. It must be noticed and replaced, or every request to
// that provider waits out its timeout on it.
func TestUpstreamClient_ReplacesADeadConnection(t *testing.T) {
	var proto atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(int64(r.ProtoMajor))
		answers("m")(w, r)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	r := startRelay(t, srv.Listener.Addr().String())

	prev := deadConnTimeout
	deadConnTimeout = 200 * time.Millisecond
	defer func() { deadConnTimeout = prev }()
	fc, _, _ := newTestChain("https://"+r.Addr().String(), "testprovider", "m")
	fc.HTTPClient = newUpstreamClient()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	fc.HTTPClient.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
	defer fc.HTTPClient.CloseIdleConnections()
	pc := fc.Cfg.Providers[0]
	call := func() error {
		_, err := fc.callProvider(context.Background(), pc, map[string]any{"model": "m"})
		return err
	}

	if err := call(); err != nil {
		t.Fatal(err)
	}
	if proto.Load() != 2 {
		t.Fatalf("spoke HTTP/%d, the test needs HTTP/2", proto.Load())
	}
	r.freeze()
	pc.Timeout = "300ms"
	deadline := time.Now().Add(5 * time.Second)
	for err := call(); err != nil; err = call() {
		if time.Now().After(deadline) {
			t.Fatalf("still on the dead connection after 5s: %v", err)
		}
	}
}
