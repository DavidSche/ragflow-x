package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
)

// OptionalAuth exists for public routes whose answer depends on who is asking
// (doc/414 §5.4: the workspace brand on the login/shell bootstrap route). It must
// never turn a bad credential into a rejection, and it must never accept a
// refresh token as an identity.
func TestOptionalAuthResolvesIdentityWithoutRejectingAnonymous(t *testing.T) {
	gin.SetMode(gin.TestMode)
	verifier := jwt.NewManager("secret", 1)
	access, refresh, _, _, err := verifier.IssuePair("user-1", "tenant-1", "alice", "operator")
	if err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.GET("/public", OptionalAuth(verifier), func(c *gin.Context) {
		c.JSON(200, gin.H{
			"user":   c.GetString(ContextUserID),
			"tenant": c.GetString(ContextTenantID),
			"role":   c.GetString(ContextRole),
		})
	})

	cases := []struct {
		name       string
		header     string
		cookie     string
		wantStatus int
		wantTenant string
	}{
		{name: "anonymous", wantStatus: 200, wantTenant: ""},
		{name: "bearer access token", header: "Bearer " + access, wantStatus: 200, wantTenant: "tenant-1"},
		{name: "access cookie", cookie: access, wantStatus: 200, wantTenant: "tenant-1"},
		{name: "refresh token is not an identity", header: "Bearer " + refresh, wantStatus: 200, wantTenant: ""},
		{name: "garbage token stays anonymous", header: "Bearer not-a-token", wantStatus: 200, wantTenant: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/public", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "rgx_access", Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantTenant == "" {
				if body := w.Body.String(); body != `{"role":"","tenant":"","user":""}` {
					t.Fatalf("caller should stay anonymous: %s", body)
				}
				return
			}
			if body := w.Body.String(); body != `{"role":"operator","tenant":"tenant-1","user":"user-1"}` {
				t.Fatalf("identity not resolved from credential: %s", body)
			}
		})
	}
}
