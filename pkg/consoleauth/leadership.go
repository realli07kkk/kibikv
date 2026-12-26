package consoleauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	ModeHeader           = "X-Kibikv-Management-Mode"
	OperationHeader      = "X-Kibikv-Operation"
	RevisionHeader       = "X-Kibikv-Min-Revision"
	HopHeader            = "X-Kibikv-Core-Hop"
	DirectoryHeader      = "X-Kibikv-Directory"
	DirectoryProofHeader = "X-Kibikv-Directory-Proof"
	DirectoryNonceHeader = "X-Kibikv-Directory-Nonce"
)

// 每个用途单独派生。内部单跳证明绑定原签名、接收节点和选主版本。
func (k Key) Attest(purpose string, fields ...string) string {
	return base64.RawURLEncoding.EncodeToString(k.Derive(purpose).sign(fields...))
}
func (k Key) ValidAttestation(proof, purpose string, fields ...string) bool {
	return hmac.Equal([]byte(proof), []byte(k.Attest(purpose, fields...)))
}
func (k Key) Hop(r *http.Request, node string, epoch int64) string {
	return k.Attest("core-forward-v1", r.Header.Get(Header), node, strconv.FormatInt(epoch, 10))
}

// 目录仅供同一 Console 信任域的服务端发现，不向浏览器暴露完整目录。
func (k Key) SignDirectory(r *http.Request, now time.Time) {
	ts := strconv.FormatInt(now.Unix(), 10)
	r.Header.Set(DirectoryHeader, ts+"."+k.Attest("console-directory-v1", r.Method, r.URL.RequestURI(), r.Host, ts))
}
func (k Key) CheckDirectory(r *http.Request, now time.Time) bool {
	s, proof, _ := strings.Cut(r.Header.Get(DirectoryHeader), ".")
	t, err := strconv.ParseInt(s, 10, 64)
	return err == nil && t >= now.Unix()-maxSkew && t <= now.Unix()+maxSkew && k.ValidAttestation(proof, "console-directory-v1", r.Method, r.URL.RequestURI(), r.Host, s)
}

// OperationDigest 绑定签名覆盖的请求目标和原始载荷，回读时不能把同号其他请求判为成功。
func OperationDigest(method, uri string, body []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n", method, uri)
	h.Write(body)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func CheckHeaders(r *http.Request) error {
	for _, k := range []string{OperationHeader, RevisionHeader, HopHeader} {
		if len(r.Header.Values(k)) > 1 || len(r.Header.Get(k)) > 128 {
			return fmt.Errorf("ambiguous control header")
		}
	}
	return nil
}

// 不改变目录数组格式。响应证明绑定当前请求、控制面范围、读取版本与完整正文。
func (k Key) DirectoryProof(nonce, scope string, rev int64, body []byte) string {
	version := strconv.FormatInt(rev, 10)
	return scope + "." + version + "." + k.Attest("directory-response-v1", nonce, scope, version, string(body))
}
func (k Key) CheckDirectoryProof(proof, nonce string, body []byte) (string, int64, error) {
	scope, tail, _ := strings.Cut(proof, ".")
	version, signature, _ := strings.Cut(tail, ".")
	rev, err := strconv.ParseInt(version, 10, 64)
	if err != nil || rev < 1 || nonce == "" || scope == "" || !k.ValidAttestation(signature, "directory-response-v1", nonce, scope, version, string(body)) {
		return "", 0, fmt.Errorf("invalid directory proof")
	}
	return scope, rev, nil
}
