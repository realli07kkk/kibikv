package status

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/realli07kkk/kibikv/pkg/shake/config"
	"github.com/realli07kkk/kibikv/pkg/shake/log"
)

func Handler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Add("Content-Type", "application/json")

	jsonBytes, err := json.Marshal(buildStat())
	if err != nil {
		log.Warnf("marshal status info failed, err=[%v]", err)
		jsonBytes = []byte(fmt.Sprintf(`{"error": "%v"}`, err))
	}
	if _, err := w.Write(jsonBytes); err != nil {
		log.Warnf("write status info failed, err=[%v]", err)
	}
}

// setStatusPort starts the status HTTP server. kibikv-shake binds it to the
// loopback interface only: the port is chosen by kibikv-dashboard, which polls
// it from the same host, and the status must not be reachable from peers.
func setStatusPort() {
	if config.Opt.Advanced.StatusPort != 0 {
		go func() {
			addr := fmt.Sprintf("127.0.0.1:%d", config.Opt.Advanced.StatusPort)
			if err := http.ListenAndServe(addr, http.HandlerFunc(Handler)); err != nil {
				log.Panicf("%v", err)
			}
		}()
		log.Infof("status information: http://127.0.0.1:%v", config.Opt.Advanced.StatusPort)
	} else {
		log.Infof("not set status port")
	}
}
