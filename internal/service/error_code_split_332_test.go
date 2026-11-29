package service

import (
	"context"
	"errors"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// doc/develop/332: 40101 is `invalid username or password` and answers 401. Three
// approval-validation sites and one route-evaluation site used to raise it as a
// 400, which meant (a) the web client printed "用户名或密码错误" for a malformed
// batch and (b) a 401 clears the session, so validating input could log the
// operator out. The repair keeps the credential meaning on 40101 and moves the
// malformed-request meanings onto the request-precondition block.
//
// The assertions below are the behaviour, not the constant: the drift gate can
// only see that a code is raised with one status, so it would equally accept
// "everything is 401". These two checks pin both halves of the split.
func TestMalformedApprovalBatchIsNotACredentialFailure(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()

	_, err := svc.BatchDecideApprovals(ctx, "some-actor", "some-tenant", "maybe", ApprovalBatchDecisionRequest{
		IDs: []string{"a"}, Comment: "looks fine",
	})
	var herr *httperr.Error
	if !errors.As(err, &herr) {
		t.Fatalf("expected a typed httperr, got %v", err)
	}
	if herr.Status != 400 {
		t.Fatalf("status = %d, want 400: a malformed body is not an authentication failure", herr.Status)
	}
	if herr.Code != httperr.CodeApprovalDecisionMalformed {
		t.Fatalf("code = %d, want %d", herr.Code, httperr.CodeApprovalDecisionMalformed)
	}
	if herr.Code == ErrInvalidCredentials.Code {
		t.Fatal("a malformed batch shares the credential code: the client would say the password is wrong")
	}

	// Control: the credential error itself must not have moved. Without this, the
	// test would pass on a tree where the approval sites were renamed and login was
	// renamed with them.
	if ErrInvalidCredentials.Status != 401 || ErrInvalidCredentials.Code != 40101 {
		t.Fatalf("login failure = %d/%d, want 401/40101", ErrInvalidCredentials.Status, ErrInvalidCredentials.Code)
	}
}

func TestRouteEvaluationValidationUsesItsOwnCodes(t *testing.T) {
	ctx := context.Background()
	svc := newRouteSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Route Evaluation Codes")
	if err != nil {
		t.Fatal(err)
	}
	// Authentication runs before body validation, so the actor has to be real:
	// with a fake one this test would prove 401 (and that is the defect it is
	// about, not the assertion it makes).
	adminID := createDoc41RouteSuite(t, svc, tenant.ID)

	// Three refusals, three codes, and none of them is 40100/40102/40101 any more: those
	// answered for approval delegation, approval-policy targets and login respectively, so a
	// client mapping the code to a sentence told the operator about the wrong domain.
	cases := []struct {
		name  string
		input RouteEvaluationRequest
		want  int
	}{
		{"missing question", RouteEvaluationRequest{Cases: []RouteEvalCaseInput{{Question: "   "}}}, httperr.CodeEvaluationQuestionRequired},
		{"unsupported kind", RouteEvaluationRequest{Cases: []RouteEvalCaseInput{{Question: "q?", ExpectedKind: "search"}}}, httperr.CodeEvaluationExpectedKindInvalid},
	}
	for _, tc := range cases {
		_, err = svc.RunRouteEvaluation(ctx, adminID, tenant.ID, tc.input)
		var herr *httperr.Error
		if !errors.As(err, &herr) {
			t.Fatalf("%s: expected a typed httperr, got %v", tc.name, err)
		}
		if herr.Status != 400 || herr.Code != tc.want {
			t.Fatalf("%s: route evaluation validation = %d/%d, want 400/%d", tc.name, herr.Status, herr.Code, tc.want)
		}
		if herr.Code == 40100 || herr.Code == 40101 || herr.Code == 40102 {
			t.Fatalf("%s: still borrowing %d, which belongs to approval delegation, login, or policy targets", tc.name, herr.Code)
		}
	}
}
