package workbench

import (
	"net/http"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

// Apply before the desktop dispatcher, which also has routes that bypass
// serveLocal. New capabilities stay closed until reviewed for managed use.
func managedRoutes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, desktopclient.HostViewPrefix) || strings.HasPrefix(r.URL.Path, "/api/") && !managedAPI(r.Method, r.URL.Path) {
			http.Error(w, "隔离项目不支持此入口", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func managedAPI(method, path string) bool {
	switch path {
	case "/api/claude-accounts", "/api/desktop-instances", "/api/notifications/events":
		return method == http.MethodGet
	case "/api/project-account":
		return method == http.MethodGet || method == http.MethodPost
	case "/api/browser/open-link":
		return method == http.MethodPost
	case "/api/proxy/local-configs", "/api/proxy/import-local":
		return false
	case "/api/environment/guest-systems":
		return method == http.MethodGet
	case "/api/environment/initialization":
		return method == http.MethodGet || method == http.MethodPost
	case "/api/launch", "/api/session", "/api/remote/manifest", "/api/handoff",
		"/api/status", "/api/account", "/api/settings", "/api/start", "/api/stop",
		"/api/appearance", "/api/host/interfaces", "/api/host/debian-mirrors",
		"/api/projects/open", "/api/projects/refresh", "/api/environment/storage",
		"/api/environment/storage/recover", "/api/environment/resources",
		"/api/terminals", "/api/browser/new", "/api/browser/tabs", "/api/browser/events",
		"/api/proxy":
		return true
	}
	if path == "/api/cli/sessions" {
		return method == http.MethodGet
	}
	if suffix, ok := strings.CutPrefix(path, "/api/cli/sessions/"); ok {
		id, action, has := strings.Cut(suffix, "/")
		if !validCLIUUID(id) {
			return false
		}
		if !has {
			return method == http.MethodGet
		}
		return method == http.MethodPost && (action == "open" || action == "continue" || action == "metadata" || action == "archive" || action == "restore")
	}
	if id, ok := strings.CutPrefix(path, "/api/agent/jobs/"); ok {
		return method == http.MethodGet && id != "" && !strings.Contains(id, "/")
	}
	if suffix, ok := strings.CutPrefix(path, "/api/desktop-instances/"); ok {
		id, action, ok := strings.Cut(suffix, "/")
		if !ok || !validClaudeID(id) {
			return false
		}
		switch action {
		case "vnc", "vnc-credentials", "input":
			return method == http.MethodGet
		case "browser", "browser-new", "browser-claude", "browser-resume", "resize", "stop", "copy-text":
			return method == http.MethodPost
		}
		return false
	}
	for _, prefix := range []string{"/api/desktop-local/", "/api/account/", "/api/terminals/", "/api/proxy/", "/api/safety/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}
