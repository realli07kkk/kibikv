package consoleauth

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const Header = "X-Codis-Console-Proof"
const maxSkew = 30
const proofCapacity = 65536

var loginName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)

func ValidUser(s string) bool {
	return loginName.MatchString(s) && !IsService(s) && s != "shared-xauth"
}

type Key [32]byte

func NewKey() Key { var key Key; _, _ = rand.Read(key[:]); return key }
func (k Key) Save(path string) error {
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if _, e = f.WriteString(hex.EncodeToString(k[:]) + "\n"); e != nil {
		return e
	}
	return f.Sync()
}
func LoadKey(filename string) (Key, error) {
	var key Key
	info, e := os.Stat(filename)
	if e != nil || !info.Mode().IsRegular() || info.Size() > 128 || info.Mode().Perm()&0077 != 0 {
		return key, fmt.Errorf("console key requires a private regular file")
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return key, fmt.Errorf("cannot read console key")
	}
	b, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(b) != 32 {
		return key, fmt.Errorf("invalid console key")
	}
	copy(key[:], b)
	if key == (Key{}) {
		return key, fmt.Errorf("empty console key")
	}
	return key, nil
}
func (k Key) sign(parts ...string) []byte {
	h := hmac.New(sha256.New, k[:])
	for _, s := range parts {
		fmt.Fprintf(h, "%d:", len(s))
		_, _ = io.WriteString(h, s)
	}
	return h.Sum(nil)
}
func (k Key) Derive(role string) Key { return Key(k.sign("codis-console-v1", role)) }

// 服务子密钥只在一个部署版本号内有效，不复用旧的全局服务密钥。
func (k Key) ForCluster(id string, generation uint64) Key {
	return k.Derive(fmt.Sprintf("cluster-v1/%s/%d", id, generation))
}

type Identity struct {
	User    string `json:"user"`
	Role    string `json:"role"`
	Product string `json:"product"`
}
type claim struct {
	Identity
	At     int64  `json:"at"`
	Nonce  string `json:"nonce"`
	Digest string `json:"digest,omitempty"`
}

// JSON 写请求绑定请求体。超大 RDB 文件保留原有流式传输，需单独保护管理链路。
func bodyDigest(r *http.Request) (string, error) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if r.ContentLength != 0 {
			return "", fmt.Errorf("read request has a body")
		}
		return "", nil
	}
	_, logicalPath := SplitClusterPath(r.URL.Path)
	if r.Method == http.MethodPost && strings.HasPrefix(logicalPath, "/api/topom/rdb-analysis/upload/") {
		return "stream", nil
	}
	const max = 8 << 20
	var buf []byte
	if r.Body != nil {
		body := r.Body
		b, err := io.ReadAll(io.LimitReader(body, max+1))
		_ = body.Close()
		if err != nil || len(b) > max {
			return "", fmt.Errorf("invalid management body")
		}
		buf = b
		r.Body = io.NopCloser(bytes.NewReader(buf))
		r.ContentLength = int64(len(buf))
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:]), nil
}

func (k Key) proof(r *http.Request, encoded string) []byte {
	if r.Header.Get(OperationHeader) != "" || r.Header.Get(RevisionHeader) != "" {
		return k.sign("cluster-request-v1", encoded, r.Method, r.Host, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get(OperationHeader), r.Header.Get(RevisionHeader))
	}
	return k.sign("v1", encoded, r.Method, r.Host, r.URL.RequestURI(), r.Header.Get("Content-Type"))
}

// Sign 的调用方持有按角色派生的子密钥，服务调用者不持有主密钥。
func (k Key) Sign(r *http.Request, id Identity, now time.Time) error {
	if !Allowed(id.Role, r) {
		return fmt.Errorf("not permitted for console role")
	}
	digest, err := bodyDigest(r)
	if err != nil {
		return err
	}
	b, err := json.Marshal(claim{Identity: id, At: now.Unix(), Nonce: rand.Text(), Digest: digest})
	if err != nil {
		return err
	}
	encoded := base64.RawURLEncoding.EncodeToString(b)
	sig := k.proof(r, encoded)
	r.Header.Set(Header, encoded+"."+base64.RawURLEncoding.EncodeToString(sig))
	return nil
}

type Verifier struct {
	Root    Key
	Product string
	mu      sync.Mutex
	seen    map[string]int64
	pruneAt int64
}

func (v *Verifier) consume(c claim, now int64) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = make(map[string]int64)
	}
	if now >= v.pruneAt {
		for k, until := range v.seen {
			if until < now {
				delete(v.seen, k)
			}
		}
		v.pruneAt = now + 5
	}
	if _, ok := v.seen[c.Nonce]; ok || len(v.seen) >= proofCapacity {
		return false
	}
	v.seen[c.Nonce] = c.At + maxSkew
	return true
}
func (v *Verifier) Verify(r *http.Request, now time.Time) (Identity, bool) {
	var c claim
	header := r.Header.Get(Header)
	if len(header) > 2048 || len(r.Header.Values(Header)) != 1 {
		return Identity{}, false
	}
	encoded, sig, ok := strings.Cut(header, ".")
	if !ok {
		return Identity{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || json.Unmarshal(b, &c) != nil || len(c.Nonce) < 24 || c.At < now.Unix()-maxSkew || c.At > now.Unix()+maxSkew || !Allowed(c.Role, r) {
		return Identity{}, false
	}
	if IsService(c.Role) {
		if c.User != c.Role || c.Product != "" {
			return Identity{}, false
		}
	} else if !ValidUser(c.User) || c.Product != v.Product {
		return Identity{}, false
	}
	mac, e := base64.RawURLEncoding.DecodeString(sig)
	if e != nil || len(mac) != 32 {
		return Identity{}, false
	}
	// 先验签再读取请求体，避免无效凭证触发大块内存分配。
	expect := v.Root.Derive(c.Role).proof(r, encoded)
	if !hmac.Equal(expect, mac) || !v.consume(c, now.Unix()) {
		return Identity{}, false
	}
	digest, err := bodyDigest(r)
	if err != nil || digest != c.Digest {
		return Identity{}, false
	}
	return c.Identity, true
}
