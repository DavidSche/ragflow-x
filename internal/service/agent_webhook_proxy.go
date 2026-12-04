package service

import (
	"context"
	"io"
	"net/http"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// AgentWebhookReply is the engine's answer to a proxied webhook request, still
// open — the handler streams it out and closes it.
//
// It is deliberately not a decoded envelope. A webhook's contract is "whatever
// the canvas says": `Immediately` mode answers a caller-chosen 200-399 status
// with a caller-chosen Content-Type, `Streaming` answers JSON after the run, and
// the test trigger answers a trace. Parsing here would make three shapes into
// one and lose the first two.
type AgentWebhookReply struct {
	Status int
	Header http.Header
	Body   io.ReadCloser
}

// ProxyAgentWebhook forwards one webhook-shaped request to the engine verbatim.
//
// No policy lives here on purpose. Whether a call may proceed is decided by the
// engine's per-user webhook credential (`agent_webhook.go` — the production
// route sits outside the engine's auth middleware precisely so that a URL is the
// only credential), and whether the canvas can serve it is decided by the
// canvas's own `mode`/`security`/`schema`. ragflow-x's job is to be transparent:
// every added check here would be a second, weaker opinion about a decision it
// cannot make.
//
// The one thing this layer does own is the transport failure. A refused
// connection is a 502 from the gateway, not a 102 from the engine, and the
// operator has to be able to tell those apart: the first means "the engine is
// down", the second means "this canvas is not configured".
func (s *Service) ProxyAgentWebhook(ctx context.Context, method, path, rawQuery string, header http.Header, body []byte) (*AgentWebhookReply, error) {
	proxier, ok := s.RAGFlow.(interface {
		ProxyRaw(context.Context, string, string, string, http.Header, []byte) (*http.Response, error)
	})
	if !ok {
		// The mock provider used by tests and offline mode has no engine to
		// forward to. Saying so is better than a nil-deref or a silent no-op.
		return nil, httperr.New(502, 50266, "the configured engine provider cannot proxy webhook traffic")
	}
	resp, err := proxier.ProxyRaw(ctx, method, path, rawQuery, header, body)
	if err != nil {
		return nil, httperr.New(502, 50266, "ragflow agent webhook is unreachable: "+err.Error())
	}
	return &AgentWebhookReply{Status: resp.StatusCode, Header: resp.Header, Body: resp.Body}, nil
}
