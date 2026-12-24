// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package rpc

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/sync2/atomic2"
	"github.com/realli07kkk/kibikv/pkg/utils/trace"
)

const (
	MethodGet  = "GET"
	MethodPut  = "PUT"
	MethodPost = "POST"
)

// maxIdleConns and maxIdleConnsPerHost keep the shared client reusing
// connections across bursts instead of dialing a new TCP connection whenever
// more than the transport default of two requests per host are in flight.
const (
	maxIdleConns          = 512
	maxIdleConnsPerHost   = 64
	idleConnTimeout       = 90 * time.Second
	transportReadBufSize  = 64 << 10
	transportWriteBufSize = 64 << 10
)

var client *http.Client

func init() {
	var dials atomic2.Int64
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, addr)
			if err == nil {
				log.Debugf("rpc: dial new connection to [%d] %s - %s",
					dials.Incr()-1, network, addr)
			}
			return c, err
		},
		MaxIdleConns:        maxIdleConns,
		MaxIdleConnsPerHost: maxIdleConnsPerHost,
		IdleConnTimeout:     idleConnTimeout,
		ReadBufferSize:      transportReadBufSize,
		WriteBufferSize:     transportWriteBufSize,
	}
	client = &http.Client{
		Transport: tr,
		Timeout:   time.Minute,
	}
}

// CloseDefaultClient drops the shared client's idle connections. Requests
// already in flight are unaffected, and later requests dial fresh connections.
// Shutdown paths and tests should call it so idle TCP connections do not
// outlive the process work.
func CloseDefaultClient() error {
	client.CloseIdleConnections()
	if c := proxyAdminClient.Load(); c != nil {
		c.CloseIdleConnections()
	}
	if s := coreSigner.Load(); s != nil {
		s.transport.CloseIdleConnections()
	}
	return nil
}

// ApiPostJsonWithContext posts args to url and aborts the request when ctx is
// canceled, which keeps metrics reporters from blocking proxy shutdown on a
// slow remote endpoint.
func ApiPostJsonWithContext(ctx context.Context, url string, args any) error {
	return apiRequestJsonContext(ctx, client, MethodPost, url, args, nil)
}

type RemoteError struct {
	Cause string
	Stack trace.Stack
}

func (e *RemoteError) Error() string {
	return e.Cause
}

func (e *RemoteError) TracedError() error {
	return &errors.TracedError{
		Cause: errors.New("[Remote Error] " + e.Cause),
		Stack: e.Stack,
	}
}

func NewRemoteError(err error) *RemoteError {
	if err == nil {
		return nil
	}
	if v, ok := err.(*RemoteError); ok {
		return v
	}
	return &RemoteError{
		Cause: err.Error(),
		Stack: errors.Stack(err),
	}
}

func responseBodyAsBytes(rsp *http.Response) ([]byte, error) {
	b, err := io.ReadAll(rsp.Body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return b, nil
}

func responseBodyAsError(rsp *http.Response) (error, error) {
	b, err := responseBodyAsBytes(rsp)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, errors.Errorf("remote error is empty")
	}
	e := &RemoteError{}
	if err := json.Unmarshal(b, e); err != nil {
		return nil, errors.Trace(err)
	}
	return e.TracedError(), nil
}

// apiMarshalJson encodes the admin API wire payload as compact JSON.
// Indentation is only a terminal-reading concern and belongs in the
// cmd/admin output layer, not on the wire.
func apiMarshalJson(v any) ([]byte, error) {
	return json.Marshal(v)
}

func apiRequestJson(method string, url string, args, reply any) error {
	return apiRequestJsonContext(context.Background(), client, method, url, args, reply)
}

func redactRPCURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid RPC URL>"
	}
	parts := strings.Split(u.Path, "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "api" && (parts[i+1] == "proxy" || parts[i+1] == "topom") {
			// 路由深度不同，NewXAuth 生成的十六进制路径段可能在资源名或操作名之后。
			// 旧路径也可能把短令牌放在首段。代理 token 同样不写入日志。
			for j := i + 2; j < len(parts); j++ {
				if len(parts[j]) == 32 || len(parts[j]) == 16 {
					if _, err := hex.DecodeString(parts[j]); err == nil {
						parts[j] = ":xauth"
					}
				}
			}
			u.RawPath, u.RawQuery, u.Fragment = "", "", ""
			u.User = nil
			break
		}
	}
	u.Path = strings.Join(parts, "/")
	return u.String()
}

func rpcRequestError(err error) error {
	if e, ok := err.(*url.Error); ok {
		safe := *e
		safe.URL = redactRPCURL(e.URL)
		return errors.Trace(&safe)
	}
	return errors.Trace(err)
}

func apiRequestJsonContext(ctx context.Context, c *http.Client, method string, url string, args, reply any) error {
	var body []byte
	if args != nil {
		b, err := apiMarshalJson(args)
		if err != nil {
			return errors.Trace(err)
		}
		body = b
	}

	// net/url 不允许把多个端口放在同一个 Host。仅对显式的集群路径拆分地址池。
	var endpoints string
	if raw, ok := strings.CutPrefix(url, "http://"); ok {
		hosts, path, managed := strings.Cut(raw, "/clusters/")
		if managed && strings.Contains(hosts, ",") {
			pool, err := coreclient.Endpoints(hosts)
			if err != nil {
				return err
			}
			endpoints = hosts
			url = "http://" + pool[0] + "/clusters/" + path
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return rpcRequestError(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}

	var start = time.Now()

	if endpoints == "" {
		endpoints = req.URL.Host
	}
	c, err = coreRequestFor(c, req, endpoints)
	if err != nil {
		return errors.Trace(err)
	}
	rsp, err := c.Do(req)
	if err != nil {
		return rpcRequestError(err)
	}
	defer func() {
		io.Copy(io.Discard, rsp.Body)
		rsp.Body.Close()
		log.Debugf("call rpc [%s] %s in %v", method, redactRPCURL(url), time.Since(start))
	}()

	if id := rsp.Header.Get(consoleauth.OperationHeader); id != "" {
		if rsp.StatusCode != 200 {
			return errors.Errorf("[%d] Core operation %s, outcome=%s", rsp.StatusCode, id, rsp.Header.Get("X-Kibikv-Outcome"))
		}
		if s := coreSigner.Load(); s != nil && s.role == consoleauth.CLI {
			log.Warnf("Core operation %s revision %s", id, rsp.Header.Get("X-Kibikv-Revision"))
		}
	}
	switch rsp.StatusCode {
	case 200:
		b, err := responseBodyAsBytes(rsp)
		if err != nil {
			return err
		}
		if reply == nil {
			return nil
		}
		if err := json.Unmarshal(b, reply); err != nil {
			return errors.Trace(err)
		} else {
			return nil
		}
	case 800, 1500:
		e, err := responseBodyAsError(rsp)
		if err != nil {
			return err
		} else {
			return e
		}
	default:
		return errors.Errorf("[%d] %s - %s", rsp.StatusCode, http.StatusText(rsp.StatusCode), redactRPCURL(url))
	}
}

func ApiGetJsonWithContext(ctx context.Context, url string, reply any) error {
	return apiRequestJsonContext(ctx, client, MethodGet, url, nil, reply)
}

func ApiGetJsonWithTimeout(url string, reply any, timeout time.Duration) error {
	if timeout <= 0 {
		return ApiGetJson(url, reply)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return apiRequestJsonContext(ctx, client, MethodGet, url, nil, reply)
}

func ApiGetJson(url string, reply any) error {
	return apiRequestJson(MethodGet, url, nil, reply)
}

func ApiPutJson(url string, args, reply any) error {
	return apiRequestJson(MethodPut, url, args, reply)
}

func ApiPutJsonWithContext(ctx context.Context, url string, args, reply any) error {
	return apiRequestJsonContext(ctx, client, MethodPut, url, args, reply)
}

func ApiPutJsonWithTimeout(url string, args, reply any, timeout time.Duration) error {
	if timeout <= 0 {
		return ApiPutJson(url, args, reply)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return apiRequestJsonContext(ctx, client, MethodPut, url, args, reply)
}

func ApiPostJson(url string, args any) error {
	return apiRequestJson(MethodPost, url, args, nil)
}

func ApiResponseError(err error) (int, string) {
	if err == nil {
		return 800, ""
	}
	b, err := apiMarshalJson(NewRemoteError(err))
	if err != nil {
		return 800, ""
	} else {
		return 800, string(b)
	}
}

func ApiResponseJson(v any) (int, string) {
	b, err := apiMarshalJson(v)
	if err != nil {
		return ApiResponseError(errors.Trace(err))
	} else {
		return 200, string(b)
	}
}

func EncodeURL(host string, format string, args ...any) string {
	var u url.URL
	u.Scheme = "http"
	u.Host = host
	u.Path = fmt.Sprintf(format, args...)
	if h, name, ok := strings.Cut(host, "/clusters/"); ok && !strings.ContainsAny(name, "/?#") && name != "" && (strings.HasPrefix(u.Path, "/api/v1/operations/") || strings.HasPrefix(u.Path, "/api/topom/") || u.Path == "/topom" || strings.HasPrefix(u.Path, "/topom/")) {
		u.Host = h
		u.Path = "/clusters/" + name + u.Path
	}
	return u.String()
}
