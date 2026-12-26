package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

const consoleCookie = "__Host-codis-console"

type managedConsole struct {
	users  *consoleUsers
	assets *assetCache
	router *ReverseProxy
}

func checkPrivateAssets(assets, dir string) error {
	abs := func(p string) (string, error) {
		v, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(v)
	}
	keydir, e := abs(dir)
	if e != nil {
		return e
	}
	root, e := abs(assets)
	if e != nil {
		return e
	}
	under := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && (rel == "." || filepath.IsLocal(rel))
	}
	if under(root, keydir) || under(keydir, root) {
		return fmt.Errorf("static and private console directories must be separate")
	}
	return filepath.WalkDir(root, func(p string, x fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if x.Type()&os.ModeSymlink != 0 {
			target, err := abs(p)
			if err != nil || !under(root, target) {
				return fmt.Errorf("external asset link in managed mode")
			}
		}
		return nil
	})
}

func newManagedConsole(cache *assetCache, router *ReverseProxy, users *consoleUsers) http.Handler {
	m := &managedConsole{users: users, assets: cache, router: router}
	return httpx.Chain(http.NewCrossOriginProtection().Handler(m), httpx.Recovery())
}

func writeConsole(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
func decodeConsole(w http.ResponseWriter, r *http.Request, v any) bool {
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 32768))
	if e != nil || httpx.DecodeStrictJSON(b, v) != nil {
		http.Error(w, "invalid console request", 400)
		return false
	}
	return true
}
func consoleIP(r *http.Request) string { ip, _, _ := net.SplitHostPort(r.RemoteAddr); return ip }
func (m *managedConsole) record(r *http.Request, name, action string, status int, before, after string) {
	outcome := "ok"
	if status >= 400 {
		outcome = "error"
	}
	m.users.log.Emit(audit.Record{At: time.Now().UnixMilli(), Kind: "admin", IP: consoleIP(r), User: name, Operation: action, Code: strconv.Itoa(status), Outcome: outcome, DB: -1, Slot: -1, Before: before, After: after})
}
func setConsoleCookie(w http.ResponseWriter, token string) {
	age := int(sessionValidity.Seconds())
	if token == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: consoleCookie, Value: token, Path: "/", MaxAge: age, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}
func (m *managedConsole) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if !decodeConsole(w, r, &in) {
		return
	}
	token, status := m.users.login(in.Name, in.Password, consoleIP(r), time.Now())
	if status != 200 {
		m.record(r, "anonymous", "login", status, "", "")
		http.Error(w, "invalid account or login temporarily unavailable", status)
		return
	}
	m.record(r, in.Name, "login", 200, "", "")
	setConsoleCookie(w, token)
	writeConsole(w, true)
}

// 仅全局账号管理员可看到可授权的 ID。拥有目录视图不代表有集群管理权限。
func (m *managedConsole) accountList() userList {
	list := m.users.list()
	list.Managed = make(map[string]string)
	for name, c := range m.router.table.Load().scopes {
		list.Managed[name] = "cluster:" + c.ID
	}
	return list
}

func (m *managedConsole) accounts(w http.ResponseWriter, r *http.Request, user consoleAccount) {
	if !user.global() {
		m.record(r, user.Name, "accounts", 403, "", "")
		http.Error(w, "global admin required", 403)
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeConsole(w, m.accountList())
	case http.MethodPut:
		var x accountUpdate
		if !decodeConsole(w, r, &x) {
			return
		}
		before := m.users.list()
		if err := m.users.apply(user.Name, x); err != nil {
			m.record(r, user.Name, "accounts", 409, "", "")
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		after := m.accountList()
		summary := func(list userList) string {
			for _, v := range list.Accounts {
				if v.Name == x.Account.Name {
					b, _ := json.Marshal(v.Grants)
					if len(b) > 1024 {
						b = []byte(fmt.Sprintf("%d grants", len(v.Grants)))
					}
					return fmt.Sprintf("revision=%d disabled=%t grants=%s", list.Revision, v.Disabled, b)
				}
			}
			return fmt.Sprintf("revision=%d absent", list.Revision)
		}
		m.record(r, user.Name, x.Op+" "+x.Account.Name, 200, summary(before), summary(after))
		writeConsole(w, after)
	default:
		http.Error(w, "method not allowed", 405)
	}
}

func (m *managedConsole) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if !read && r.Header.Get("X-Codis-Console") != "1" {
		http.Error(w, "missing console request header", 403)
		return
	}
	p := r.URL.Path
	if p == "/console/login" && r.Method == http.MethodPost {
		m.login(w, r)
		return
	}
	cookie, err := r.Cookie(consoleCookie)
	var token string
	if err == nil && len(cookie.Value) <= 128 {
		token = cookie.Value
	}
	user, ok := m.users.authenticate(token, time.Now())
	if !ok {
		if read && p == "/favicon.ico" {
			w.Header().Set("Content-Type", "image/x-icon")
			http.ServeContent(w, r, "favicon.ico", time.Time{}, bytes.NewReader(loginFavicon))
			return
		}
		if read && (p == "/" || p == "/index.html") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, loginPage)
			return
		}
		http.Error(w, "console login required", 401)
		return
	}
	if expected := r.Header.Get("X-Codis-Account"); expected != "" && expected != user.Name {
		http.Error(w, "console identity changed", 401)
		return
	}
	switch p {
	case "/", "/index.html":
		if !read {
			http.Error(w, "method not allowed", 405)
			return
		}
		if r.URL.Query().Get("mock") == "1" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		index := m.assets.files["/index.html"]
		if index == nil {
			http.NotFound(w, r)
			return
		}
		data, _ := json.Marshal(m.router.table.Load().display(user))
		tag := append([]byte(`<script type="application/json" id="console-user">`), data...)
		tag = append(tag, []byte("</script>")...)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(bytes.Replace(index.body, []byte("<!--CONSOLE_ACCOUNT-->"), tag, 1))
		return
	case "/console/logout":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", 405)
			return
		}
		m.users.logout(token)
		setConsoleCookie(w, "")
		m.record(r, user.Name, "logout", 200, "", "")
		writeConsole(w, true)
		return
	case "/console/me":
		if !read {
			http.Error(w, "method not allowed", 405)
			return
		}
		writeConsole(w, m.router.table.Load().display(user))
		return
	case "/console/tls":
		if !read {
			http.Error(w, "method not allowed", 405)
			return
		}
		m.router.transportStatus(w)
		return
	case "/console/accounts":
		m.accounts(w, r, user)
		return
	case "/console/audit":
		if !read || !user.global() && user.role("*") != consoleauth.Auditor {
			http.Error(w, "access denied", 403)
			return
		}
		q, e := audit.Parse(r.URL.Query())
		if e != nil {
			http.Error(w, "invalid audit query", 400)
			return
		}
		writeConsole(w, m.users.log.Query(r.Context(), q))
		return
	case "/list", "/list/":
		if !read {
			http.Error(w, "method not allowed", 405)
			return
		}
		snapshot := m.router.table.Load()
		names := slices.Clone(snapshot.names)
		names = slices.DeleteFunc(names, func(name string) bool { return snapshot.role(user, name) == "" })
		if names == nil {
			names = []string{}
		}
		w.Header().Set("X-Codis-Account", user.Name)
		writeConsole(w, names)
		return
	}
	if m.assets.serve(w, r) {
		return
	}
	params, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil || len(params["forward"]) != 1 {
		http.Error(w, "expected a single product", 400)
		return
	}
	product := params.Get("forward")
	snapshot := m.router.table.Load()
	role := snapshot.role(user, product)
	if product == "" || !consoleauth.Allowed(role, r) {
		m.record(r, user.Name, "forbidden", 403, "", "")
		http.Error(w, "access denied", 403)
		return
	}
	proxy := snapshot.routes[product]
	if proxy == nil {
		http.Error(w, "unknown product", 403)
		return
	}
	// 不允许浏览器传入服务凭据或影响下游认证的头。拷贝请求避免改变原请求。
	out := r.Clone(r.Context())
	for k := range out.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-codis-") {
			out.Header.Del(k)
		}
	}
	for _, h := range []string{consoleauth.DirectoryHeader, consoleauth.DirectoryNonceHeader, consoleauth.DirectoryProofHeader, consoleauth.HopHeader, "Cookie", "Authorization", "Proxy-Authorization", "X-Real-IP", "X-Forwarded-For", "Forwarded", "X-Forwarded-Host", "X-Forwarded-Proto", "Connection", "Upgrade"} {
		out.Header.Del(h)
	}
	root := m.users.root
	if c, managed := snapshot.scopes[product]; managed {
		params.Del("forward")
		out.URL.RawQuery = params.Encode()
		out.URL.Path = "/clusters/" + c.Name + out.URL.Path
		out.URL.RawPath = ""
		product = c.ID
		out = coreclient.WithCluster(out, c)
		root = root.ForCluster(c.ID, c.Generation)
	}
	sign := func(req *http.Request) error {
		return root.Derive(role).Sign(req, consoleauth.Identity{User: user.Name, Role: role, Product: product}, time.Now())
	}
	if _, native := m.router.loader.(*nativeLoader); native {
		if consoleauth.CheckHeaders(out) != nil {
			http.Error(w, "invalid control headers", 400)
			return
		}
		out = coreclient.WithSigner(out, sign)
	} else if err := sign(out); err != nil {
		http.Error(w, "invalid console request", 400)
		return
	}
	proxy.ServeHTTP(w, out)
}
