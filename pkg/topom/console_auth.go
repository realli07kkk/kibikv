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
			// FE 不应把配置遗漏的节点当成已受保护的节点。
			if r.Header.Get(consoleauth.Header) != "" {
				t.audit.RejectedConsoleAuth(r)
				http.Error(w, "Dashboard console authentication not configured", http.StatusForbidden)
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
			http.Error(w, "Dashboard authorization required", http.StatusForbidden)
			return
		}
		r.Header.Del(consoleauth.Header)
		next.ServeHTTP(w, audit.WithActor(r, id.User))
	})
}
