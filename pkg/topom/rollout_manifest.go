package topom

import (
	stdcontext "context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

// 发布程序和制品许可只来自管理员控制的本地目录。任务请求不能指定路径、命令或下载地址。
type rolloutManifest struct {
	Hook        string `json:"hook"`
	SHA256      string `json:"sha256"`
	MinOnline   int    `json:"min_online"`
	Drain       int    `json:"drain_seconds"`
	Verify      int    `json:"verify_seconds"`
	Soak        int    `json:"soak_seconds"`
	fingerprint string
}

func rolloutFile(path string, limit int64, executable bool) ([]byte, error) {
	invalid := fmt.Errorf("invalid rollout file or permissions")
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, invalid
	}
	d, e := os.Stat(filepath.Dir(path))
	if e != nil || !d.IsDir() || d.Mode().Perm()&0022 != 0 {
		return nil, invalid
	}
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() < 1 || st.Size() > limit || st.Mode().Perm()&0022 != 0 ||
		executable && st.Mode().Perm()&0111 == 0 {
		return nil, invalid
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, invalid
	}
	defer f.Close()
	if cur, e := f.Stat(); e != nil || !os.SameFile(cur, st) {
		return nil, invalid
	}
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(b)) != st.Size() {
		return nil, invalid
	}
	return b, nil
}

func loadRollout(path string) (rolloutManifest, error) {
	var m rolloutManifest
	raw, err := rolloutFile(path, 16<<10, false)
	if err != nil || httpx.DecodeStrictJSON(raw, &m) != nil {
		return m, fmt.Errorf("rollout manifest unavailable")
	}
	sha, e := hex.DecodeString(m.SHA256)
	if e != nil || len(sha) != sha256.Size || hex.EncodeToString(sha) != m.SHA256 || m.MinOnline < 1 || m.MinOnline > 127 ||
		m.Drain < 1 || m.Drain > 300 || m.Verify < 5 || m.Verify > 180 || m.Soak < 1 || m.Soak > 300 {
		return m, fmt.Errorf("invalid rollout manifest")
	}
	hook, err := rolloutFile(m.Hook, 16<<20, true)
	if err != nil {
		return m, err
	}
	h := sha256.New()
	h.Write(raw)
	h.Write([]byte{0})
	h.Write(hook)
	m.fingerprint = hex.EncodeToString(h.Sum(nil))
	return m, nil
}

// 输出可能包含运维凭据。既不捕获输出，也不传递 Core 的环境和文件描述符。
func (s *Topom) rolloutHookChecked(ctx stdcontext.Context, m rolloutManifest, phase, token, boot string, check func(stdcontext.Context) bool) error {
	if phase != "prepare" && check == nil {
		return fmt.Errorf("missing rollout confirmation")
	}
	switch phase {
	case "prepare", "withdraw", "install", "restore":
	default:
		return fmt.Errorf("invalid rollout step")
	}
	cur, err := loadRollout(s.config.ProxyRolloutFile)
	if err != nil || cur != m || !s.IsOnline() || ctx.Err() != nil {
		return fmt.Errorf("rollout interrupted or changed")
	}
	ctx, cancel := stdcontext.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.Hook, phase, s.config.ProductName, token, m.SHA256, boot)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	cmd.Dir = filepath.Dir(m.Hook)
	cmd.WaitDelay = time.Second
	if err := s.confirmOwnershipContext(ctx); err != nil {
		return err
	}
	if phase != "prepare" {
		if err := s.recordTaskStep(ctx, ops.Rollout, token, phase, rolloutHash(boot, m.SHA256), false); err != nil {
			return err
		}
	}
	// 记录意向、最终排空检查都可能跨过选主版本变更或总截止时间。不能用早先的确认继续发令。
	if check != nil {
		if !check(ctx) || ctx.Err() != nil {
			return fmt.Errorf("deployment condition changed")
		}
		if cur, err := loadRollout(s.config.ProxyRolloutFile); err != nil || cur != m {
			return fmt.Errorf("rollout interrupted or changed")
		}
	}
	if ctx.Err() != nil || !s.IsOnline() || s.confirmOwnershipContext(ctx) != nil || ctx.Err() != nil {
		return fmt.Errorf("deployment condition changed")
	}
	if cmd.Run() != nil || ctx.Err() != nil || !s.IsOnline() || s.confirmOwnershipContext(ctx) != nil {
		return fmt.Errorf("deployment not confirmed")
	}
	if phase != "prepare" {
		return s.recordTaskStep(ctx, ops.Rollout, token, phase, rolloutHash(boot, m.SHA256), true)
	}
	return nil
}
