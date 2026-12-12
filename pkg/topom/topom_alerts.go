package topom

import (
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/alert"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

func (s *apiServer) Alerts(w http.ResponseWriter, r *http.Request) {
	if err := s.verifyXAuth(r); err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a := s.topom.alerts.Load()
	if a == nil || !s.topom.IsOnline() {
		if r.Method == http.MethodPut {
			s.writeError(w, fmt.Errorf("alerts unavailable"))
			return
		}
		status := "disabled"
		if s.topom.config.AlertsEnabled {
			status = "storage_error"
		}
		s.writeJSON(w, alert.View{Status: status})
		return
	}
	if r.Method == http.MethodPut {
		var c alert.Change
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
		if err != nil || httpx.DecodeStrictJSON(data, &c) != nil {
			s.writeError(w, fmt.Errorf("invalid alert request"))
			return
		}
		if err = a.Apply(c, time.Now().Unix()); err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.writeJSON(w, a.View())
}
