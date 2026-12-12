package proxy

import (
	"bytes"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 绝不把脚本自定义错误、凭据、键、重定向地址或完整回复当作标签保存。
var diagnosticErrorCodes = func() map[string]string {
	codes := make(map[string]string)
	for _, v := range strings.Fields("ERR WRONGTYPE NOAUTH WRONGPASS NOPERM OOM NOSCRIPT READONLY EXECABORT BUSY BUSYKEY LOADING MASTERDOWN MISCONF CLUSTERDOWN CROSSSLOT ASK MOVED TRYAGAIN NOSUPPORT NOGROUP WRONGID IDMPOTENT UNBLOCKED NOREPLICAS NOTBUSY") {
		codes[v] = v
	}
	return codes
}()

func diagnosticErrorCode(resp *redis.Resp, frame []byte) string {
	var value []byte
	if resp != nil && resp.IsError() {
		value = resp.Value
	} else if len(frame) > 0 && frame[0] == '-' {
		value = frame[1:]
	}
	value = value[:min(len(value), 24)]
	if i := bytes.IndexAny(value, " \r\n"); i >= 0 {
		value = value[:i]
	}
	if code := diagnosticErrorCodes[string(value)]; code != "" {
		return code
	}
	return "OTHER"
}

func (p *latencyProbe) readyResponse(r *Request, typ redis.RespType, resp *redis.Resp, frame []byte) {
	if p == nil {
		return
	}
	p.ready(r, typ)
	if d := p.trace.detail; d != nil {
		if len(frame) > 0 {
			d.record.Output = int64(len(frame))
		} else if resp != nil {
			d.record.Output = mirrorRespSize(resp)
		}
	}
	event := &p.trace.event
	switch event.Outcome {
	case "policy_denied":
		event.ErrorCode = "COMMAND_DENIED"
	case "rate_limited":
		event.ErrorCode = "RATE_LIMIT"
	case "backend_io":
		event.ErrorCode = "BACKEND_IO"
	case "local_error", "backend_error":
		event.ErrorCode = diagnosticErrorCode(resp, frame)
	}
}

func (d LatencyData) commandName(name string) string {
	if d.Commands[name] == nil && len(d.Commands) >= latencyMaxSeries {
		return "(other)"
	}
	return name
}
func (d LatencyData) errorCount(name, code string, count uint64) {
	if code == "" || count == 0 {
		return
	}
	if d.Errors[name] == nil {
		d.Errors[name] = make(map[string]uint64)
	}
	d.Errors[name][code] += count
}
