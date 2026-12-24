package alert

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 仅接受 Core 本地配置的目的地。规则、响应和历史都只引用名称。
type Channel struct {
	Name        string   `toml:"name" json:"-"`
	Type        string   `toml:"type" json:"-"`
	URL         string   `toml:"url" json:"-"`
	Secret      string   `toml:"secret" json:"-"`
	SMTP        string   `toml:"smtp" json:"-"`
	ImplicitTLS bool     `toml:"implicit_tls" json:"-"`
	From        string   `toml:"from" json:"-"`
	To          []string `toml:"to" json:"-"`
	Username    string   `toml:"username" json:"-"`
	Password    string   `toml:"password" json:"-"`
}

func ValidateChannels(list []Channel) error {
	seen := map[string]bool{}
	if len(list) > 32 {
		return fmt.Errorf("too many alert channels")
	}
	for _, c := range list {
		if !nameRE.MatchString(c.Name) || seen[c.Name] {
			return fmt.Errorf("invalid or duplicate alert channel name")
		}
		seen[c.Name] = true
		switch c.Type {
		case "webhook", "feishu", "wecom":
			u, err := url.Parse(c.URL)
			if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Scheme != "https" && !(u.Scheme == "http" && c.Type == "webhook") || c.Secret != "" && c.Type != "feishu" {
				return fmt.Errorf("invalid alert endpoint or secret")
			}
		case "email":
			host, port, err := net.SplitHostPort(c.SMTP)
			n, e := strconv.Atoi(port)
			if err != nil || host == "" || e != nil || n <= 0 || n > 65535 || len(c.To) == 0 || len(c.To) > 16 || (c.Password == "") != (c.Username == "") {
				return fmt.Errorf("invalid alert SMTP settings")
			}
			for _, addr := range append([]string{c.From}, c.To...) {
				a, err := mail.ParseAddress(addr)
				if err != nil || a.Address != addr || strings.ContainsAny(addr, "\r\n") {
					return fmt.Errorf("invalid alert address")
				}
			}
		default:
			return fmt.Errorf("unknown alert channel type")
		}
	}
	return nil
}

const timeout = 5 * time.Second

var httpClient = &http.Client{Timeout: timeout, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}

func (c Channel) send(product string, r Record) bool {
	text := fmt.Sprintf("[KibiKV] %s %s %s %s %s %s=%g %s", product, r.Severity, r.Action, r.RuleID, r.Resource, r.Metric, r.Value, time.Unix(r.At, 0).UTC().Format(time.RFC3339))
	text += r.Guide.message()
	var payload any
	switch c.Type {
	case "email":
		return c.mail(text, nil)
	case "webhook":
		payload = map[string]any{"product": product, "record": r}
	case "wecom":
		payload = map[string]any{"msgtype": "text", "text": map[string]string{"content": text}}
	case "feishu":
		v := map[string]any{"msg_type": "text", "content": map[string]string{"text": text}}
		if c.Secret != "" {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			mac := hmac.New(sha256.New, []byte(ts+"\n"+c.Secret))
			v["timestamp"] = ts
			v["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
		}
		payload = v
	default:
		return false
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	resp, err := httpClient.Post(c.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	if c.Type == "webhook" {
		return true
	}
	var result struct {
		Code    *int `json:"code"`
		Legacy  *int `json:"StatusCode"`
		ErrCode *int `json:"errcode"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&result); err != nil {
		return false
	}
	if c.Type == "wecom" {
		return result.ErrCode != nil && *result.ErrCode == 0
	}
	if result.Code != nil {
		return *result.Code == 0
	}
	return result.Legacy != nil && *result.Legacy == 0
}

func (c Channel) mail(text string, roots *x509.CertPool) bool {
	host, _, _ := net.SplitHostPort(c.SMTP)
	deadline := time.Now().Add(timeout)
	conn, err := net.DialTimeout("tcp", c.SMTP, timeout)
	if err != nil {
		return false
	}
	defer conn.Close()
	if conn.SetDeadline(deadline) != nil {
		return false
	}
	cfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: roots}
	if c.ImplicitTLS {
		conn = tls.Client(conn, cfg)
	}
	cl, err := smtp.NewClient(conn, host)
	if err != nil {
		return false
	}
	defer cl.Close()
	if !c.ImplicitTLS && cl.StartTLS(cfg) != nil {
		return false
	}
	if c.Username != "" && cl.Auth(smtp.PlainAuth("", c.Username, c.Password, host)) != nil {
		return false
	}
	if cl.Mail(c.From) != nil {
		return false
	}
	for _, addr := range c.To {
		if cl.Rcpt(addr) != nil {
			return false
		}
	}
	w, err := cl.Data()
	if err != nil {
		return false
	}
	_, err = fmt.Fprintf(w, "From: %s\r\nTo: undisclosed-recipients:;\r\nSubject: KibiKV alert\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", c.From, time.Now().Format(time.RFC1123Z), text)
	if err != nil || w.Close() != nil {
		return false
	}
	_ = cl.Quit()
	return true
}

// 单协程保证同一告警的触发与恢复按序发送。通知 I/O 不持有状态锁。
func (e *Engine) Run(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case x := <-e.queue:
			var failed []string
			for _, name := range x.channels {
				select {
				case <-stop:
					return
				default:
				}
				if !e.channels[name].send(e.product, x.record) {
					failed = append(failed, name)
				}
			}
			e.complete(x, failed)
		}
	}
}
func (e *Engine) complete(x delivery, failed []string) {
	if len(failed) > 0 {
		e.failedNotifications.Add(1)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := len(e.state.History) - 1; i >= 0; i-- {
		r := &e.state.History[i]
		if r.Seq != x.record.Seq {
			continue
		}
		r.Delivery = "sent"
		r.Failed = failed
		if len(failed) == len(x.channels) {
			r.Delivery = "failed"
		} else if len(failed) > 0 {
			r.Delivery = "partial"
		}
		e.degraded = e.file.Write(&e.state) != nil
		return
	}
}

// SendTask 只向管理员预先配置的 Webhook 投递固定字段。控制器已在独立通知记录中
// 保存发送意图，任何不明确的响应都不由 HTTP 客户端重试或改投其他地址。
func (c Channel) SendTask(ctx context.Context, cluster string, generation uint64, id, kind, state string, window int64) bool {
	if c.Type != "webhook" {
		return false
	}
	payload := map[string]any{"cluster_id": cluster, "generation": generation, "task_id": id, "kind": kind, "state": state, "scheduled_at": window}
	b, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(b))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.GetBody = nil
	cl := *httpClient
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cl.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
