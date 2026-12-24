package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/localstate"
)

const (
	sessionValidity    = 8 * time.Hour
	maxSessions        = 4096
	maxConsoleUsers    = 256
	passwordIterations = 600000
)

type consoleAccount struct {
	Name     string            `json:"name"`
	Grants   map[string]string `json:"grants"`
	Disabled bool              `json:"disabled"`
}

func (a consoleAccount) role(product string) string {
	if a.Disabled {
		return ""
	}
	if v := a.Grants[product]; v != "" {
		return v
	}
	return a.Grants["*"]
}
func (a consoleAccount) global() bool { return a.role("*") == consoleauth.Admin }

func validGrant(s string) bool {
	if id, ok := strings.CutPrefix(s, "cluster:"); ok {
		u, e := uuid.Parse(id)
		return e == nil && u != uuid.Nil && u.String() == id
	}
	return s == "*" || models.ValidateProduct(s) == nil
}

func (s *routeSnapshot) role(a consoleAccount, name string) string {
	if c, ok := s.scopes[name]; ok {
		if a.Disabled {
			return ""
		}
		return a.Grants["cluster:"+c.ID]
	}
	return a.role(name)
}

// 只为本次界面展示投影名称。授权始终从同一份不可变路由快照重新求值。
func (s *routeSnapshot) display(a consoleAccount) consoleAccount {
	a.Grants = maps.Clone(a.Grants)
	for name := range s.scopes {
		a.Grants[name] = s.role(a, name)
	}
	return a
}

type credential struct {
	consoleAccount
	Salt []byte `json:"salt"`
	Hash []byte `json:"hash"`
}
type accountFile struct {
	Revision int64                 `json:"revision"`
	Users    map[string]credential `json:"users"`
}

func (s accountFile) validate() error {
	if s.Revision <= 0 || len(s.Users) > maxConsoleUsers {
		return fmt.Errorf("invalid revision or user count")
	}
	hasAdmin := false
	grants := 0
	for name, a := range s.Users {
		if name != a.Name || !consoleauth.ValidUser(name) || len(a.Salt) != 24 || len(a.Hash) != 32 || len(a.Grants) == 0 || len(a.Grants) > 128 {
			return fmt.Errorf("invalid account or grants")
		}
		for product, role := range a.Grants {
			grants++
			if grants > 4096 || len(product) > 96 || !validGrant(product) || !consoleauth.IsRole(role) {
				return fmt.Errorf("invalid product or role")
			}
		}
		if a.global() {
			hasAdmin = true
		}
	}
	if !hasAdmin {
		return fmt.Errorf("at least one active global administrator is required")
	}
	return nil
}

type accountUpdate struct {
	Expected *int64         `json:"expected_revision"`
	Op       string         `json:"operation"`
	Account  consoleAccount `json:"account"`
	Password string         `json:"password,omitempty"`
}
type userList struct {
	Managed  map[string]string `json:"managed,omitempty"`
	Revision int64             `json:"revision"`
	Accounts []consoleAccount  `json:"accounts"`
}
type consoleSession struct {
	name string
	end  time.Time
}
type loginAttempt struct {
	count int
	until time.Time
}
type consoleUsers struct {
	mu       sync.Mutex
	file     localstate.File
	state    accountFile
	sessions map[[32]byte]consoleSession
	failures map[string]loginAttempt
	slots    chan struct{}
	root     consoleauth.Key
	log      *audit.Log
}

func passwordKey(password string, salt []byte) []byte {
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordIterations, 32)
	if err != nil {
		return nil
	}
	return key
}
func newPassword(password string) ([]byte, []byte, error) {
	if len(password) < 12 || len(password) > 256 || strings.TrimSpace(password) == "" {
		return nil, nil, fmt.Errorf("password must contain 12 to 256 bytes")
	}
	salt := make([]byte, 24)
	_, _ = rand.Read(salt)
	return salt, passwordKey(password, salt), nil
}

func accountStorage(dir string) (localstate.File, error) {
	return localstate.Open(dir, "codis-fe", "accounts.json", 1<<20)
}

// 只在显式初始化时创建，绝不重建或覆盖已有账号目录。
func initConsole(dir string, in io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(in, 259))
	if err != nil || len(data) >= 259 {
		return fmt.Errorf("invalid password input")
	}
	password := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if strings.ContainsAny(password, "\r\n") {
		return fmt.Errorf("expected one password on stdin")
	}
	salt, hash, e := newPassword(password)
	if e != nil {
		return e
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("console initialization requires a new directory")
	}
	key := consoleauth.NewKey()
	if err = key.Save(filepath.Join(dir, "gateway.key")); err != nil {
		return err
	}
	for _, role := range []string{consoleauth.CLI, consoleauth.HA, consoleauth.Proxy} {
		if err = key.Derive(role).Save(filepath.Join(dir, role+".key")); err != nil {
			return err
		}
	}
	f, e := accountStorage(dir)
	if e != nil {
		return e
	}
	return f.Write(accountFile{Revision: 1, Users: map[string]credential{"admin": {consoleAccount: consoleAccount{Name: "admin", Grants: map[string]string{"*": consoleauth.Admin}}, Salt: salt, Hash: hash}}})
}
func loadConsoleUsers(dir string) (*consoleUsers, error) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("private console directory required")
	}
	root, err := consoleauth.LoadKey(filepath.Join(dir, "gateway.key"))
	if err != nil {
		return nil, err
	}
	f, e := accountStorage(dir)
	if e != nil {
		return nil, e
	}
	c := &consoleUsers{file: f, root: root, sessions: make(map[[32]byte]consoleSession), failures: make(map[string]loginAttempt), slots: make(chan struct{}, 4)}
	if ok, err := f.Read(&c.state); err != nil || !ok || c.state.validate() != nil {
		return nil, fmt.Errorf("missing or invalid console accounts")
	}
	c.log = audit.Open(audit.Settings{AuditEnabled: true, AuditDirectory: filepath.Join(dir, "audit"), AuditFileBytes: 4 << 20, AuditKeepFiles: 8, AuditDays: 30, AuditQueue: 1024}, "console", "codis-fe")
	return c, nil
}
func (c *consoleUsers) list() userList {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := userList{Revision: c.state.Revision}
	for _, name := range slices.Sorted(maps.Keys(c.state.Users)) {
		v.Accounts = append(v.Accounts, c.state.Users[name].consoleAccount)
	}
	return v
}
func (c *consoleUsers) apply(actor string, change accountUpdate) error {
	var salt, hash []byte
	if change.Password != "" {
		var e error
		salt, hash, e = newPassword(change.Password)
		if e != nil {
			return e
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Users[actor].global() {
		return fmt.Errorf("global administrator required")
	}
	if change.Expected == nil || *change.Expected != c.state.Revision {
		return fmt.Errorf("account revision changed")
	}
	next := accountFile{Revision: c.state.Revision + 1, Users: maps.Clone(c.state.Users)}
	a := change.Account
	old, exists := next.Users[a.Name]
	switch change.Op {
	case "delete":
		if !exists {
			return fmt.Errorf("unknown account")
		}
		delete(next.Users, a.Name)
	case "save":
		if !exists && change.Password == "" {
			return fmt.Errorf("new account requires a password")
		}
		a.Grants = maps.Clone(a.Grants)
		old.consoleAccount = a
		if change.Password != "" {
			old.Salt, old.Hash = salt, hash
		}
		next.Users[a.Name] = old
	default:
		return fmt.Errorf("unknown account action")
	}
	if e := next.validate(); e != nil {
		return e
	}
	if e := c.file.Write(next); e != nil {
		return fmt.Errorf("unable to persist accounts")
	}
	c.state = next
	for key, s := range c.sessions {
		if s.name == a.Name {
			delete(c.sessions, key)
		}
	}
	return nil
}

func (c *consoleUsers) authenticate(token string, now time.Time) (consoleAccount, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := sha256.Sum256([]byte(token))
	s, ok := c.sessions[id]
	if !ok || !now.Before(s.end) {
		delete(c.sessions, id)
		return consoleAccount{}, false
	}
	a, ok := c.state.Users[s.name]
	return a.consoleAccount, ok && !a.Disabled
}
func (c *consoleUsers) logout(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.sessions, sha256.Sum256([]byte(token)))
}
func (c *consoleUsers) login(name, password, ip string, now time.Time) (string, int) {
	if len(password) > 256 || len(name) > 64 {
		return "", 401
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	default:
		return "", 429
	}
	c.mu.Lock()
	for k, v := range c.failures {
		if !now.Before(v.until) {
			delete(c.failures, k)
		}
	}
	attempt := c.failures[ip]
	if attempt.count >= 10 || attempt.count == 0 && len(c.failures) >= 4096 {
		c.mu.Unlock()
		return "", 429
	}
	if attempt.count == 0 {
		attempt.until = now.Add(time.Minute)
	}
	attempt.count++
	c.failures[ip] = attempt
	a, exists := c.state.Users[name]
	revision := c.state.Revision
	c.mu.Unlock()
	// 不存在的账号同样执行完整的口令派生。耗时操作不持有会话锁。
	salt := a.Salt
	if !exists {
		salt = c.root[:24]
	}
	key := passwordKey(password, salt)
	if subtle.ConstantTimeCompare(key, a.Hash) != 1 || !exists || a.Disabled {
		return "", 401
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if revision != c.state.Revision {
		return "", 401
	}
	delete(c.failures, ip)
	for id, s := range c.sessions {
		if !now.Before(s.end) {
			delete(c.sessions, id)
		}
	}
	if len(c.sessions) >= maxSessions {
		return "", 429
	}
	token := rand.Text() + rand.Text()
	c.sessions[sha256.Sum256([]byte(token))] = consoleSession{name, now.Add(sessionValidity)}
	return token, 200
}
