package service

import (
	"strings"
)

// webhookBeginFailClosedIssue is the save-time half of the engine's
// fail-closed webhook default (doc/develop/370 §8).
//
// The engine refuses every call to a webhook canvas whose Begin node has no
// `security` block, and every call to one whose `auth_type` is "none" without
// an explicit `allow_anonymous: true`. It has to refuse silently (its answer is
// `102`, and it deliberately does not say which of the two states it is in, so
// an unauthenticated probe cannot read the configuration) — which means an
// author only learns about it by publishing, wiring up a client and watching the
// first request be rejected.
//
// This check says it at save time, where an author can act on it. It is a
// warning, not an error: a webhook canvas with a closed gate still compiles,
// still publishes, and is a legitimate "not ready for traffic" state.
//
// Three details are mirrored from the engine on purpose, because a validator
// that disagrees with the runner is worse than no validator:
//
//  1. `mode` is compared case-insensitively. ragflow-x writes `Webhook`; older
//     canvases carry `webhook`, and the engine accepts both (370 §B1).
//  2. `security` must be an object. The engine's lookup is a type assertion, so
//     a canvas whose DSL carries the block as a JSON *string* — what an
//     imported canvas sometimes has — is an empty block there, i.e. fail-closed.
//     Reading the string here would warn about nothing and then fail at runtime.
//  3. `allow_anonymous` is truthy in exactly the way the engine's
//     isTruthyAllowAnonymous reads it (`true`, 1, "1", "true", "yes", "on").
//     `"false"` is a string, and a string is not a boolean, so it must not read
//     as an opt-in.
func webhookBeginFailClosedIssue(node *agentGraphNode) (AgentDslIssue, bool) {
	mode, _ := node.params["mode"].(string)
	if !strings.EqualFold(strings.TrimSpace(mode), "webhook") {
		return AgentDslIssue{}, false
	}

	// One decision, not two. The engine's two fail-closed branches (no security
	// block at all; auth_type "none" or unset without an opt-in) both end in the
	// same refusal, and a block that carries neither an auth_type nor the opt-in
	// is the same closed gate however it was spelled. Splitting them here would
	// mean two branches that always agree - the shape that makes a validator
	// drift from its runner.
	security, _ := node.params["security"].(map[string]interface{})
	authType, _ := security["auth_type"].(string)
	if authType != "" && !strings.EqualFold(authType, "none") {
		// token / basic / jwt authenticate the caller; no gate is closed.
		return AgentDslIssue{}, false
	}
	if webhookAllowAnonymous(security["allow_anonymous"]) {
		return AgentDslIssue{}, false
	}
	return agentNodeIssue(
		"webhook_security_fail_closed", agentIssueWarning, node, "security",
		"this Start node is a webhook whose security gate is closed (no security block, or auth_type \"none\" "+
			"without allow_anonymous): the engine refuses every call. Set allow_anonymous to true to accept "+
			"public calls, or fill in a token/basic/jwt block",
	), true
}

// webhookAllowAnonymous reads `allow_anonymous` the way the engine's
// isTruthyAllowAnonymous does (internal/handler/agent_webhook_security.go).
func webhookAllowAnonymous(value interface{}) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	return false
}
