package app

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"mindfs/internal/profile"
)

// RecoverTransfer 在启动解析 profile 之前运行。manifest 有明确决定时按决定收尾；
// 没有决定（进程在 POST ready 之后、写决定之前崩溃）时拿当前激活 profile 的凭据
// 去旧主控查一次真实状态：只有 commit/abort 才动本机身份，active 或查不到都保持。
func RecoverTransfer(ctx context.Context, configDir string) (bool, error) {
	configDir = strings.TrimSpace(configDir)
	if configDir == "" {
		return false, nil
	}
	store := profile.NewStore(configDir)
	path := transferManifestPathFor(store)
	manifest, err := readTransferManifest(path)
	if err != nil || manifest == nil {
		return false, err
	}
	switch manifest.Decision {
	case transferDecisionAborted:
		return true, cleanupTransfer(store, manifest)
	case transferDecisionCommitted:
		return recoverCommittedTransfer(ctx, store, manifest)
	default:
		return recoverUndecidedTransfer(ctx, store, path, manifest)
	}
}

func recoverCommittedTransfer(ctx context.Context, store *profile.Store, manifest *transferManifest) (bool, error) {
	a := &localAdmin{store: store}
	if err := a.applyCommitted(ctx, manifest); err != nil {
		active := activeProfileName(store)
		log.Printf("[transfer] recovery of %s failed: 身份未变（仍为 profile %q），需人工重试: %v", manifest.TransferID, active, err)
		return true, fmt.Errorf("transfer: 身份未变（当前 profile %q），需人工重试: %w", active, err)
	}
	logTransferApplied(manifest.Profile)
	return true, cleanupTransfer(store, manifest)
}

func activeProfileName(store *profile.Store) string {
	sel, err := store.ResolveForRead("")
	if err != nil {
		return "<unknown>"
	}
	if sel.Name == "" {
		return "<default>"
	}
	return sel.Name
}

func recoverUndecidedTransfer(ctx context.Context, store *profile.Store, path string, manifest *transferManifest) (bool, error) {
	cred, err := transferCredentialFromActiveProfile(store)
	if err != nil {
		// 凭据读不到不能当作 abort，也不能删 staging；保持原身份让运维重新 accept。
		log.Printf("[transfer] recovery: cannot load active credentials for %s; identity unchanged: %v", manifest.TransferID, err)
		return false, nil
	}
	if manifest.TransferID == "" || manifest.InstanceID != cred.instance || manifest.TargetRole != cred.role {
		log.Printf("[transfer] recovery: staged transfer %s does not match active %s/%s; identity unchanged", manifest.TransferID, cred.instance, cred.role)
		return false, nil
	}
	baseURL, err := normalizeControllerURL(manifest.ControllerURL)
	if err != nil {
		log.Printf("[transfer] recovery: bad controller_url in manifest %s; identity unchanged: %v", manifest.TransferID, err)
		return false, nil
	}
	a := &localAdmin{store: store}
	tr, err := a.fetchTransfer(ctx, baseURL, manifest.TransferID, cred)
	if err != nil {
		log.Printf("[transfer] recovery: cannot query %s for %s; identity unchanged, retry needed: %v", baseURL, manifest.TransferID, err)
		return false, nil
	}
	if tr.ID != manifest.TransferID || tr.ToInstanceID != cred.instance || tr.TargetRole != cred.role {
		log.Printf("[transfer] recovery: %s no longer targets active %s/%s; identity unchanged", manifest.TransferID, cred.instance, cred.role)
		return false, nil
	}
	switch {
	case isAbortedTransfer(tr.State):
		return true, cleanupTransfer(store, manifest)
	case isCommittedTransfer(tr.State):
		decided := *manifest
		decided.Decision = transferDecisionCommitted
		decided.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := writeTransferManifest(path, &decided); err != nil {
			return true, err
		}
		return recoverCommittedTransfer(ctx, store, &decided)
	default:
		// standby / quiesce / snapshot 都还没有 commit；本机保持原身份。
		log.Printf("[transfer] recovery: %s is still %s; identity unchanged", manifest.TransferID, tr.State)
		return false, nil
	}
}
