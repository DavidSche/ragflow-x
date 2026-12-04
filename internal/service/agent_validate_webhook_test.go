package service

import (
	"context"
	"testing"
)

// webhookChatDsl is validChatDsl with the Start node turned into a webhook and
// the given security block, so each case differs only in that block.
func webhookChatDsl(mode interface{}, security interface{}) map[string]interface{} {
	dsl := validChatDsl()
	params := map[string]interface{}{"mode": mode}
	if security != nil {
		params["security"] = security
	}
	dsl["components"].(map[string]interface{})["begin"] = map[string]interface{}{
		"obj": map[string]interface{}{"component_name": "Begin", "params": params},
	}
	return dsl
}

// TestValidateAgentDSLWarnsAboutAClosedWebhookGate pins the save-time half of
// the fail-closed default.
//
// The engine answers every call on such a canvas with 102 and deliberately does
// not say why (an unauthenticated probe must not learn whether a canvas has any
// security config at all). That silence is right for the probe and useless for
// the author: without this check the sequence is publish, wire up a client,
// watch the first call be rejected, then guess. Every case below is a shape that
// *saves* and *publishes* and then refuses all traffic.
func TestValidateAgentDSLWarnsAboutAClosedWebhookGate(t *testing.T) {
	cases := []struct {
		name     string
		mode     interface{}
		security interface{}
	}{
		{
			name:     "no security block",
			mode:     "Webhook",
			security: nil,
		},
		{
			name:     "empty security object",
			mode:     "Webhook",
			security: map[string]interface{}{},
		},
		{
			name:     "security carried as a JSON string",
			mode:     "Webhook",
			security: `{"auth_type":"none","allow_anonymous":true}`,
		},
		{
			name:     "auth_type none without allow_anonymous",
			mode:     "Webhook",
			security: map[string]interface{}{"auth_type": "none"},
		},
		{
			name:     "auth_type none with allow_anonymous false",
			mode:     "Webhook",
			security: map[string]interface{}{"auth_type": "none", "allow_anonymous": false},
		},
		{
			// A string is not a boolean. The engine's isTruthyAllowAnonymous
			// accepts "true"/"1"/"yes"/"on" and nothing else, so "false" is a
			// closed gate — and reading it as an opt-in here would silence the
			// warning for a canvas that refuses every call.
			name:     "allow_anonymous as the string false",
			mode:     "Webhook",
			security: map[string]interface{}{"auth_type": "none", "allow_anonymous": "false"},
		},
		{
			// Lowercase mode is what ragflow-x used to write; the engine accepts
			// it (370 §B1), so the warning must too.
			name:     "lowercase mode",
			mode:     "webhook",
			security: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newAuthzSvc(t)
			tenant, err := svc.CreateTenant(context.Background(), "TenantWebhookGate")
			if err != nil {
				t.Fatal(err)
			}
			report := svc.ValidateAgentDSL(context.Background(), agentScope(tenant.ID), webhookChatDsl(tc.mode, tc.security), "agent_canvas")
			if !containsCode(report.Warnings, "webhook_security_fail_closed") {
				t.Fatalf("want webhook_security_fail_closed in %v", issueCodes(report.Warnings))
			}
			// A warning, not an error: a closed gate is a legitimate state, and
			// the canvas still publishes.
			if containsCode(report.Errors, "webhook_security_fail_closed") {
				t.Fatal("a closed webhook gate must not block saving")
			}
		})
	}
}

// TestValidateAgentDSLAcceptsAnOpenWebhookGate is the other side: no warning
// where the engine would accept traffic. A validator that warns on correct
// canvases trains authors to ignore it.
func TestValidateAgentDSLAcceptsAnOpenWebhookGate(t *testing.T) {
	cases := []struct {
		name     string
		mode     interface{}
		security interface{}
	}{
		{
			name:     "allow_anonymous true",
			mode:     "Webhook",
			security: map[string]interface{}{"auth_type": "none", "allow_anonymous": true},
		},
		{
			name:     "allow_anonymous as the string true",
			mode:     "Webhook",
			security: map[string]interface{}{"auth_type": "none", "allow_anonymous": "true"},
		},
		{
			name:     "allow_anonymous as one",
			mode:     "Webhook",
			security: map[string]interface{}{"auth_type": "none", "allow_anonymous": float64(1)},
		},
		{
			// A configured token is a closed gate that actually authenticates,
			// so it is not the fail-closed state and never was.
			name: "token auth",
			mode: "Webhook",
			security: map[string]interface{}{
				"auth_type": "token",
				"token":     map[string]interface{}{"token_header": "X-Webhook-Token", "token_value": "fixture-token"},
			},
		},
		{
			// Not a webhook at all: a conversational Start has no gate to be
			// closed, and warning about one would be noise on every chat canvas.
			name:     "conversational start",
			mode:     "conversational",
			security: nil,
		},
		{
			name:     "no mode at all",
			mode:     nil,
			security: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newAuthzSvc(t)
			tenant, err := svc.CreateTenant(context.Background(), "TenantWebhookOpen")
			if err != nil {
				t.Fatal(err)
			}
			report := svc.ValidateAgentDSL(context.Background(), agentScope(tenant.ID), webhookChatDsl(tc.mode, tc.security), "agent_canvas")
			if containsCode(report.Warnings, "webhook_security_fail_closed") {
				t.Fatalf("no warning expected, got %v", issueCodes(report.Warnings))
			}
		})
	}
}
