package migration

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/shake/client"
	"github.com/realli07kkk/kibikv/pkg/shake/client/proto"
)

// 每次重连使用新的会话核实端点身份。服务端拒绝时不将回复（可能含凭证）写入诊断。
func resumeCommand(c *client.Redis, args ...any) (string, error) {
	if err := c.TrySend(args...); err != nil {
		return "", err
	}
	reply, err := c.Receive()
	if err != nil {
		var serverErr proto.RedisError
		if errors.As(err, &serverErr) {
			return "", errors.New("resume handshake rejected")
		}
		return "", err
	}
	s, ok := reply.(string)
	if !ok {
		return "", errors.New("invalid resume reply")
	}
	return s, nil
}

func resumePrimary(ctx context.Context, ep Endpoint, address, id string) (*client.Redis, string, error) {
	var d net.Dialer
	var conn net.Conn
	var err error
	if ep.Trust != nil {
		if !ep.TLS || !ep.Trust.valid() {
			return nil, "", fmt.Errorf("invalid resume TLS profile")
		}
		conn, err = ep.Trust.peer().Dial(ctx, &d, "tcp", address)
	} else if ep.TLS {
		// 续传不能降低传输安全性。额外连接使用系统信任库和主机名校验。
		td := tls.Dialer{NetDialer: &d}
		conn, err = td.DialContext(ctx, "tcp", address)
	} else {
		conn, err = d.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, "", err
	}
	c := client.NewStream(conn)
	keep := false
	defer func() {
		if !keep {
			c.Close()
		}
	}()
	deadline, _ := ctx.Deadline()
	if err := c.SetDeadline(deadline); err != nil {
		return nil, "", err
	}
	if ep.Password != "" {
		args := []any{"AUTH"}
		if ep.Username != "" {
			args = append(args, ep.Username)
		}
		reply, err := resumeCommand(c, append(args, ep.Password)...)
		if err != nil {
			return nil, "", err
		}
		if reply != "OK" {
			return nil, "", errors.New("resume authentication failed")
		}
	}
	info, err := resumeCommand(c, "INFO", "server")
	if err != nil {
		return nil, "", err
	}
	if id == "" || infoValue(info, "run_id") != id {
		return nil, "", errors.New("endpoint identity changed")
	}
	replication, err := resumeCommand(c, "INFO", "replication")
	if err != nil {
		return nil, "", err
	}
	if infoValue(replication, "role") != "master" {
		return nil, "", errors.New("endpoint no longer primary")
	}
	keep = true
	return c, replication, nil
}

func resumeCovered(info, replID string, offset int64) bool {
	if replID == "" || infoValue(info, "master_replid") != replID || infoValue(info, "repl_backlog_active") != "1" || offset < 0 || offset == math.MaxInt64 {
		return false
	}
	first, e1 := strconv.ParseInt(infoValue(info, "repl_backlog_first_byte_offset"), 10, 64)
	end, e2 := strconv.ParseInt(infoValue(info, "master_repl_offset"), 10, 64)
	history, e3 := strconv.ParseInt(infoValue(info, "repl_backlog_histlen"), 10, 64)
	return e1 == nil && e2 == nil && e3 == nil && first > 0 && first <= offset+1 && offset <= end && history == end-first+1
}

// 不重建写连接，不重新发起全量。只允许在原 worker 已确认的下一个字节接入同一条复制流。
func sourceReconnector(s *Spec, src, dst nodes) func(context.Context, string, string, int64) (*client.Redis, int64, error) {
	return func(parent context.Context, address, replID string, offset int64) (*client.Redis, int64, error) {
		ctx, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()
		index := slices.Index(src.addresses, address)
		if index < 0 || len(src.identities) != len(src.addresses) || len(dst.addresses) == 0 || len(dst.identities) != len(dst.addresses) {
			return nil, 0, errors.New("missing endpoint identity")
		}
		for i, target := range dst.addresses {
			c, _, err := resumePrimary(ctx, s.Target, target, dst.identities[i])
			if err != nil {
				return nil, 0, fmt.Errorf("target identity: %w", err)
			}
			c.Close()
		}
		c, info, err := resumePrimary(ctx, s.Source, address, src.identities[index])
		if err != nil {
			return nil, 0, err
		}
		keep := false
		defer func() {
			if !keep {
				c.Close()
			}
		}()
		if !resumeCovered(info, replID, offset) {
			return nil, 0, errors.New("replication history unavailable")
		}
		reply, err := resumeCommand(c, "REPLCONF", "CAPA", "psync2")
		if err != nil {
			return nil, 0, err
		}
		if reply != "OK" {
			return nil, 0, errors.New("PSYNC2 required")
		}
		reply, err = resumeCommand(c, "PSYNC", replID, strconv.FormatInt(offset+1, 10))
		if err != nil {
			return nil, 0, err
		}
		if reply != "CONTINUE "+replID {
			return nil, 0, errors.New("source refused exact partial synchronization")
		}
		if err = c.SetDeadline(time.Time{}); err != nil {
			return nil, 0, err
		}
		keep = true
		end, _ := strconv.ParseInt(infoValue(info, "master_repl_offset"), 10, 64)
		return c, end, nil
	}
}
