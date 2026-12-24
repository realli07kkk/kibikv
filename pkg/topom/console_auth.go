package topom

import (
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
)

func (t *Topom) consoleAuth(next http.Handler) http.Handler {
	if t.verifier == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Console 不应把配置遗漏的节点当成已受保护的节点。
			if r.Header.Get(consoleauth.Header) != "" {
				t.audit.RejectedConsoleAuth(r)
				http.Error(w, "Core console authentication not configured", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, ok := t.verifier.Verify(r, time.Now())
		if !ok {
			t.audit.RejectedConsoleAuth(r)
			http.Error(w, "Core authorization required", http.StatusForbidden)
			return
		}
		if t.managed != nil {
			r, ok = t.managedRequest(r, id.Role)
			if !ok {
				http.Error(w, "operation unavailable on managed Core", http.StatusForbidden)
				return
			}
		}
		r.Header.Del(consoleauth.Header)
		next.ServeHTTP(w, audit.WithActor(r, id.User))
	})
}
