package audit

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type actorKey struct{}

// WithActor 仅供已完成身份验证的服务端调用，绝不读取调用方自报的身份头。
func WithActor(r *http.Request, user string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), actorKey{}, user))
}
func Actor(r *http.Request) string {
	if user, ok := r.Context().Value(actorKey{}).(string); ok && user != "" && len(user) <= 256 {
		return user
	}
	return "shared-xauth"
}

type recorder struct {
	http.ResponseWriter
	code int
}

func (w *recorder) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *recorder) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = 200
	}
	return w.ResponseWriter.Write(b)
}
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *recorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func management(r *http.Request) Record {
	addr, _, _ := net.SplitHostPort(r.RemoteAddr)
	// Pattern 来自 ServeMux 注册表，不能使用含有密钥和动态参数的 URL。
	op, _, _ := strings.Cut(r.Pattern, "/{")
	if !strings.Contains(op, "/api/") {
		op = "unknown"
	}
	return Record{Kind: "admin", Operation: op, User: Actor(r), IP: addr, DB: -1, Slot: -1, At: time.Now().UnixMilli()}
}

// 签名验证失败时尚无可信身份和路由模板，不能记录原始路径、请求头或自报账号。
func (l *Log) RejectedConsoleAuth(r *http.Request) {
	if l == nil {
		return
	}
	v := management(r)
	v.Operation, v.User = "console_auth", "unauthenticated"
	v.Code, v.Outcome = "403", "error"
	l.Emit(v)
}

func (l *Log) AcceptedShutdown(r *http.Request) {
	if l == nil {
		return
	}
	v := management(r)
	v.Outcome = "accepted"
	l.Emit(v)
}

func (l *Log) Middleware(state func() string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if l == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/api/") || r.Method == http.MethodGet || r.Method == http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			before := state()
			out := &recorder{ResponseWriter: w}
			completed := false
			defer func() {
				if !completed || out.code == 0 {
					out.code = 500
				}
				v := management(r)
				if strings.HasSuffix(v.Operation, "/shutdown") && out.code == 200 {
					return
				}
				v.Before, v.After = before, state()
				v.Code = strconv.Itoa(out.code)
				v.Outcome = "ok"
				if out.code >= 400 {
					v.Outcome = "error"
				}
				v.Duration = time.Since(start).Microseconds()
				l.Emit(v)
			}()
			next.ServeHTTP(out, r)
			completed = true
		})
	}
}
