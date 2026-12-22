package proxy

import (
	"crypto/tls"
	"errors"
	"log"
	"net"
	"time"
)

// A call that ends without any HTTP response has three possible causes: the
// model hangs, its provider is down, or this machine has no network (a board
// that lost its Wi-Fi). One call cannot tell them apart, but the rest of the
// request can. So nobody is penalized when the call fails, only once another
// provider answers. If none answers and at least one could not even be
// reached, the network is to blame: every model keeps its place, and the next
// request starts with the best one again.

// silentCall is an upstream call that got no HTTP response.
type silentCall struct {
	providerID, modelID string
	// unreachable: no connection came about (see connectFailed), which
	// concerns the provider and all its models.
	unreachable bool
}

// silentCalls holds the silent calls of one request until it is clear who is
// to blame for them.
type silentCalls struct {
	calls  []silentCall
	online bool // a provider answered, so the network works
}

// errOffline is returned when no provider answered and at least one could not
// be reached.
var errOffline = errors.New("no provider could be reached")

// note takes in the result of one attempt.
func (s *silentCalls) note(fc *FallbackChain, providerID, modelID string, res attemptResult) {
	switch {
	case res.resp != nil:
		s.online = true
	case res.outcome == outSilent || res.outcome == outUnreachable:
		s.calls = append(s.calls, silentCall{providerID, modelID, res.outcome == outUnreachable})
	}
	if s.online && len(s.calls) > 0 {
		s.penalize(fc)
	}
}

// settle ends a request that was not answered. It reports whether the
// network looks down.
func (s *silentCalls) settle(fc *FallbackChain) (offline bool) {
	for _, c := range s.calls {
		if c.unreachable {
			log.Printf("fallback: no provider answered and %s could not be reached — is the network down? No model is cooled down", c.providerID)
			return true
		}
	}
	s.penalize(fc)
	return false
}

// penalize lets an unreachable provider rest briefly as a whole, and a model
// that hung on its own.
func (s *silentCalls) penalize(fc *FallbackChain) {
	for _, c := range s.calls {
		if c.unreachable {
			fc.RateLimiter.SetCooldown(c.providerID, time.Now().Add(unreachableCooldown))
			fc.ReliabilityTracker.Record(c.providerID, false)
			log.Printf("fallback: %s is unreachable — provider cooldown %s", c.providerID, unreachableCooldown)
			continue
		}
		v := classifyFailure(nil)
		fc.applyPenalty(c.providerID, c.modelID, v)
		log.Printf("fallback: %s/%s %s", c.providerID, c.modelID, v.reason)
	}
	s.calls = nil
}

// includes reports whether the model was already asked in vain, or its
// provider found unreachable.
func (s *silentCalls) includes(providerID, modelID string) bool {
	if s == nil {
		return false
	}
	for _, c := range s.calls {
		if c.providerID == providerID && (c.unreachable || c.modelID == modelID) {
			return true
		}
	}
	return false
}

// connectFailed reports whether the provider was never reached: the name
// lookup or the connection failed, or something else answered at its address
// (the login page of a public Wi-Fi has the wrong certificate).
func connectFailed(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	var cert *tls.CertificateVerificationError
	return errors.As(err, &cert)
}
