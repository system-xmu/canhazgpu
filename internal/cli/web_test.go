package cli

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardLoginURL(t *testing.T) {
	for _, loginURL := range []string{
		"",
		"/session/start?next=%2F&provider=example",
		"https://auth.example.test/sign-in?next=%2F&provider=example",
	} {
		t.Run(loginURL, func(t *testing.T) {
			server := &webServer{loginURL: loginURL}
			response := httptest.NewRecorder()
			server.handleIndex(response, httptest.NewRequest(http.MethodGet, "/", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("unexpected status: %d", response.Code)
			}
			expected := `data-login-url="` + template.HTMLEscapeString(loginURL) + `"`
			if !strings.Contains(response.Body.String(), expected) {
				t.Fatalf("dashboard does not contain %q", expected)
			}
		})
	}
}

func TestWebRejectsInvalidLoginURL(t *testing.T) {
	original := webLoginURL
	t.Cleanup(func() { webLoginURL = original })
	for _, loginURL := range []string{
		"javascript:alert(1)",
		"data:text/html,example",
		"https://auth.example.test/%zz",
	} {
		t.Run(loginURL, func(t *testing.T) {
			webLoginURL = loginURL
			err := runWeb(webCmd, nil)
			if err == nil || !strings.Contains(err.Error(), "--login-url") {
				t.Fatalf("expected invalid login URL error, got %v", err)
			}
		})
	}
}
