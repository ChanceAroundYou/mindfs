package app

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/nodeinfo"
)

// transferPollInterval 是 worker/edge 查询「有没有指定我继任」的间隔。
// 交接是低频、人驱动的操作（主控面板上发起，用户不会盯着秒表），15 秒的
// 发现延迟无感；5 秒会让每台从节点每天多打 ~1.7 万次空请求，过 relay 还各占
// 一条数据通道。真正需要毫秒级的 ready/commit 阶段由交接流程自己的短轮询负责。
const transferPollInterval = 15 * time.Second

// startTransferPoller 让没有前端的 worker 也能接受主控交接。
// 它只用已有的 relay 凭据向主控查询，不开放 /local/api/* 给 relay 调用。
func startTransferPoller(ctx context.Context, admin *localAdmin) {
	if admin == nil || admin.profile.Explicit {
		return
	}
	if admin.role != nodeinfo.RoleWorker && admin.role != nodeinfo.RoleEdge {
		return
	}
	cred, err := admin.transferCredential()
	if err != nil || cred.token == "" || cred.instance == "" {
		return
	}
	var primaryURL string
	if admin.opts.Relay != nil {
		primaryURL = admin.opts.Relay.PrimaryURL
	} else if admin.opts.ControlSync != nil {
		primaryURL = admin.opts.ControlSync.PrimaryURL
	}
	base := relayBaseFromConfig(primaryURL)
	if base == "" {
		return
	}

	ticker := time.NewTicker(transferPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pollTransferForSelf(ctx, admin, base, cred)
		}
	}
}

func pollTransferForSelf(ctx context.Context, admin *localAdmin, base string, cred transferCredential) {
	q := url.Values{}
	q.Set("instance_id", cred.instance)
	q.Set("role", cred.role)
	raw, err := admin.transferHTTP(ctx, "GET", base, "/api/control-plane/transfer?"+q.Encode(), cred, nil, true, 1<<20)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[transfer] poll target=%s: %v", cred.instance, err)
		}
		return
	}
	var payload struct {
		Transfers []struct {
			ID           string `json:"id"`
			ToInstanceID string `json:"to_instance_id"`
			TargetRole   string `json:"target_role"`
		} `json:"transfers"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		log.Printf("[transfer] poll decode target=%s: %v", cred.instance, err)
		return
	}
	for _, tr := range payload.Transfers {
		if tr.ID == "" || tr.ToInstanceID != cred.instance || tr.TargetRole != cred.role {
			continue
		}
		result, err := admin.AcceptTransfer(ctx, api.LocalTransferAcceptRequest{
			ControllerURL: base,
			TransferID:    tr.ID,
		})
		if err != nil {
			log.Printf("[transfer] accept %s: %v", tr.ID, err)
			continue
		}
		if result.RequiresManual {
			log.Printf("[transfer] %s staged and committed; manual restart required", tr.ID)
		}
		return
	}
}
