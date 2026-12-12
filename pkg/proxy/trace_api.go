package proxy

import (
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func (s *apiServer) Trace(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	d := s.proxy.router
	if req.Method == http.MethodPut {
		var p TraceCapture
		b, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 16384))
		if err != nil || httpx.DecodeStrictJSON(b, &p) != nil {
			s.writeError(w, fmt.Errorf("invalid trace request"))
			return
		}
		if err = d.configureTrace(p, time.Now()); err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.writeJSON(w, d.traceSnapshot(time.Now()))
}
func (c *ApiClient) Trace(p *TraceCapture) (*TraceSnapshot, error) {
	path := c.encodeURL("/api/proxy/trace/%s", c.xauth)
	v := new(TraceSnapshot)
	if p != nil {
		return v, rpc.ApiPutJsonWithTimeout(path, p, v, c.timeout)
	}
	return v, rpc.ApiGetJsonWithTimeout(path, v, c.timeout)
}
