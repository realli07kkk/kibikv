package topom

import (
	stdcontext "context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 引擎操作只接受结构化参数。地址从拓扑解析，禁止把后端错误、请求体或凭据回传给控制台。
func (a *apiServer) engineRequest(w http.ResponseWriter, r *http.Request, body any, limit int64) bool {
	w.Header().Set("Cache-Control", "no-store")
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return false
	}
	if body == nil {
		return true
	}
	data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if e != nil || httpx.DecodeStrictJSON(data, body) != nil {
		a.writeError(w, fmt.Errorf("invalid engine request"))
		return false
	}
	return true
}

func (s *Topom) engineClient(ctx stdcontext.Context, addr string, timeout time.Duration) (*redis.Client, error) {
	return redis.NewClientWithContext(ctx, addr, s.config.BackendAuthIdentity(), timeout)
}
