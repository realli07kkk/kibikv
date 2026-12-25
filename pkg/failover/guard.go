package failover

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	redis "github.com/redis/go-redis/v9"
)

// LocalGuard 仅由执行服务按已登记的进程启动标识选择。本机连接不复用，不自动重发命令。
// socket、授权文件及 ACL 口令均归该执行服务持有，不来自管理请求。
type LocalGuard struct {
	Socket, Grant, Password string
}

func (g LocalGuard) Promote(ctx context.Context, t models.Term, f *models.Failover, valid func() error) error {
	if f == nil || f.ClusterIdentity != t.ClusterIdentity || f.Epoch != t.Epoch || t.Phase != models.RecoveryOnly || f.Phase != models.PromotionPossiblySubmitted || f.FenceGeneration <= 0 || f.ProofRevision <= 0 || f.Revision <= 0 || valid == nil || g.Password == "" || !filepath.IsAbs(g.Socket) || !filepath.IsAbs(g.Grant) {
		return ErrDenied
	}
	if err := valid(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	client := redis.NewClient(&redis.Options{Network: "unix", Addr: g.Socket, Username: "kibikv-fence", Password: g.Password, Protocol: 2, DisableIdentity: true, MaxRetries: -1, DialerRetries: 1, PoolSize: 1, MaxActiveConns: 1, ContextTimeoutEnabled: true, DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second})
	defer client.Close()
	conn := client.Conn()
	defer conn.Close()
	id, err := conn.ClientID(ctx).Result()
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%s-%d-%d-%s-%s-%d-%d-%d", f.ID, f.Generation, t.Epoch, t.Owner, f.OperationID, f.FenceGeneration, f.ProofRevision, f.Revision)
	if err := conn.ClientSetName(ctx, name).Err(); err != nil {
		return err
	}
	if err := valid(); err != nil {
		return err
	}
	file, err := os.OpenFile(g.Grant, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(g.Grant)
	expiry, _ := ctx.Deadline()
	_, err = fmt.Fprintf(file, "%d %d %d %s %d %s %s\n", expiry.UnixMilli(), f.Offset, f.MaxDown, f.Candidate.BootID, id, f.History, name)
	if err == nil {
		err = file.Sync()
	}
	if e := file.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = valid(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	cmd := redis.NewStatusCmd(ctx, "REPLICAOF", "NO", "ONE")
	if err = conn.Process(ctx, cmd); err != nil {
		return err
	}
	if cmd.Val() != "OK" {
		return ErrDenied
	}
	return nil
}
