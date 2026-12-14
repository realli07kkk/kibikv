package redis

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// AsyncMigration 是所选 DB 的迁移连接快照。连接可以在两次批处理之间保持空闲。
type AsyncMigration struct {
	Target  string      `json:"target"`
	Used    int         `json:"used"`
	Timeout int         `json:"timeout_ms"`
	LastUse int         `json:"last_use_ms"`
	Idle    int         `json:"idle_ms"`
	Sending int         `json:"sending"`
	Blocked int         `json:"blocked"`
	Batch   *AsyncBatch `json:"batch,omitempty"`
}

type AsyncBatch struct {
	Keys    int `json:"keys"`
	Timeout int `json:"timeout_ms"`
	Bulks   int `json:"max_bulks"`
	Bytes   int `json:"max_bytes"`
	Emitted int `json:"emitted"`
}

// 使用字段名而非数组位置，不能原样返回未识别的服务端载荷。
func statusFields(data any, fields map[string]any) bool {
	a, e := replyValues(data)
	if e != nil || len(a) != len(fields)*2 {
		return false
	}
	for i := 0; i < len(a); i += 2 {
		name, e := replyString(a[i])
		if e != nil {
			return false
		}
		v, ok := fields[name]
		if !ok {
			return false
		}
		delete(fields, name)
		switch dst := v.(type) {
		case *string:
			*dst, e = replyString(a[i+1])
		case *int:
			*dst, e = replyInt(a[i+1])
			if *dst < 0 {
				return false
			}
		case *any:
			*dst = a[i+1]
		default:
			return false
		}
		if e != nil {
			return false
		}
	}
	return true
}

func parseAsyncMigration(data any) (*AsyncMigration, error) {
	if data == nil {
		return nil, nil
	}
	var v AsyncMigration
	var host string
	var port int
	var batch any
	ok := statusFields(data, map[string]any{"host": &host, "port": &port, "used": &v.Used, "timeout": &v.Timeout,
		"lastuse": &v.LastUse, "since_lastuse": &v.Idle, "sending_msgs": &v.Sending, "blocked_clients": &v.Blocked, "batched_iterator": &batch})
	if !ok || port < 1 || port > 65535 || len(host) == 0 || len(host) > 255 || strings.ContainsAny(host, "\x00\r\n\t ") {
		return nil, fmt.Errorf("invalid migration status")
	}
	v.Target = net.JoinHostPort(host, strconv.Itoa(port))
	if batch != nil {
		b := &AsyncBatch{}
		if !statusFields(batch, map[string]any{"keys": &b.Keys, "timeout": &b.Timeout, "maxbulks": &b.Bulks, "maxbytes": &b.Bytes, "emitted_msgs": &b.Emitted}) {
			return nil, fmt.Errorf("invalid migration batch")
		}
		v.Batch = b
	}
	return &v, nil
}

func (c *Client) AsyncMigrationStatus() (*AsyncMigration, error) {
	data, err := c.Do("SLOTSMGRT-ASYNC-STATUS")
	if err != nil {
		return nil, err
	}
	return parseAsyncMigration(data)
}
