package kanban

import (
	"context"
	"database/sql"
	"sync"
)

// Project Router 4b 进程内责任动作认领（G-WTQ）：
// 仅串行化同一进程、同一 *sql.DB 句柄、同一 ActionID 的检查与执行，避免两个
// ProjectRecovery 句柄并发读到「尚未发生」后各自调用 Write/Deliver/Act。
// 不同动作使用不同键可并行；等待通过 channel 支持 ctx 取消；登记表只在取放
// 引用计数时短暂加锁，不持全局锁进入数据库或运行时回调，最后一个引用离开后
// 立即删除条目。这里不是跨进程锁，也不代表外部系统恰好一次。

type projectRecoveryClaimKey struct {
	db       *sql.DB
	actionID string
}

type projectRecoveryClaim struct {
	token chan struct{}
	refs  int
}

var projectRecoveryClaims = struct {
	mu    sync.Mutex
	locks map[projectRecoveryClaimKey]*projectRecoveryClaim
}{locks: map[projectRecoveryClaimKey]*projectRecoveryClaim{}}

func acquireProjectRecoveryClaim(ctx context.Context, db *sql.DB, actionID string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := projectRecoveryClaimKey{db: db, actionID: actionID}
	projectRecoveryClaims.mu.Lock()
	claim := projectRecoveryClaims.locks[key]
	if claim == nil {
		claim = &projectRecoveryClaim{token: make(chan struct{}, 1)}
		claim.token <- struct{}{}
		projectRecoveryClaims.locks[key] = claim
	}
	claim.refs++
	projectRecoveryClaims.mu.Unlock()

	select {
	case <-claim.token:
		if err := ctx.Err(); err != nil {
			releaseProjectRecoveryClaim(key, claim, true)
			return nil, err
		}
		var once sync.Once
		return func() {
			once.Do(func() { releaseProjectRecoveryClaim(key, claim, true) })
		}, nil
	case <-ctx.Done():
		releaseProjectRecoveryClaim(key, claim, false)
		return nil, ctx.Err()
	}
}

func releaseProjectRecoveryClaim(key projectRecoveryClaimKey, claim *projectRecoveryClaim, held bool) {
	if held {
		claim.token <- struct{}{}
	}
	projectRecoveryClaims.mu.Lock()
	claim.refs--
	if claim.refs == 0 && projectRecoveryClaims.locks[key] == claim {
		delete(projectRecoveryClaims.locks, key)
	}
	projectRecoveryClaims.mu.Unlock()
}
