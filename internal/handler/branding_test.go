package handler

// doc/414 §5.4: the workspace brand must reach every signed-in role. Only
// platform_admin/tenant_admin hold `branding:read`, so the login/shell bootstrap
// route resolves the brand from the caller's session instead of the permission.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func TestPublicBrandingUsesCallerTenantWhenSignedIn(t *testing.T) {
	svc := newHandlerTestService(t)
	tenant := newHandlerTestTenant(t, svc, "brand-a")
	if err := svc.SetBranding(t.Context(), tenant, "品牌复验", ""); err != nil {
		t.Fatalf("set tenant branding: %v", err)
	}

	h := New(svc)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	// The real route runs behind middleware.OptionalAuth, which only sets the
	// tenant claim; the handler must not require branding:read to use it.
	r.GET("/branding/public", func(c *gin.Context) {
		if tenantID := c.GetHeader("X-Test-Tenant"); tenantID != "" {
			c.Set(middleware.ContextTenantID, tenantID)
			c.Set(middleware.ContextUserID, "operator-1")
			c.Set(middleware.ContextRole, "operator")
		}
		c.Next()
	}, h.PublicBranding)

	signedIn := httptest.NewRequest(http.MethodGet, "/branding/public", nil)
	signedIn.Header.Set("X-Test-Tenant", tenant)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, signedIn)
	if w.Code != http.StatusOK {
		t.Fatalf("public branding must stay reachable: %d %s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, "品牌复验") {
		t.Fatalf("signed-in caller must see its workspace brand: %s", body)
	}
	// The answer now depends on who asks, so no shared cache may store it.
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("session-dependent branding must not be cacheable: %q", cc)
	}

	anonymous := httptest.NewRequest(http.MethodGet, "/branding/public", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, anonymous)
	if w.Code != http.StatusOK {
		t.Fatalf("anonymous branding must stay reachable: %d", w.Code)
	}
	fresh := w.Body.String()
	if strings.Contains(fresh, "品牌复验") {
		t.Fatalf("anonymous caller must not see a tenant brand: %s", fresh)
	}
	if !strings.Contains(fresh, service.DefaultBrandName) {
		t.Fatalf("anonymous caller should fall back to the platform brand: %s", fresh)
	}
}
