package mindfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
)

// Explicit registration and inferred evidence must support the same delivery size.
const projectReviewFileLimit = 64

func normalizeProjectCompletionItems(items []AcceptanceItemInput) ([]AcceptanceItemInput, error) {
	if len(items) == 0 || len(items) > projectReviewFileLimit {
		return nil, fmt.Errorf("project closeout: invalid evidence count %d", len(items))
	}
	out := make([]AcceptanceItemInput, 0, len(items))
	for _, v := range items {
		row, err := normalizeAcceptanceItems([]AcceptanceItemInput{v})
		if err != nil {
			return nil, err
		}
		if row[0].EvidenceRef != v.EvidenceRef {
			return nil, fmt.Errorf("project closeout: invalid or truncated evidence reference")
		}
		out = append(out, row[0])
	}
	return out, nil
}

func projectCompletionItems(ctx context.Context, store *TaskStore, task Task, run *Runflow, base ProjectDeliveryBaseline, status string) ([]AcceptanceItemInput, error) {
	var items []AcceptanceItemInput
	var paths []string
	if status == "passed" {
		switch {
		case base.DirectReply:
			items = append(items, AcceptanceItemInput{Text: "已复核的回复", EvidenceClass: AcceptanceIndependentVerification, EvidenceRef: projectDirectReplyRef(base.DirectDigest)})
		case base.DirectFiles != "":
			paths = directReviewFiles(base.DirectFiles)
		case base.DeliveryFiles != "":
			if json.Unmarshal([]byte(base.DeliveryFiles), &paths) != nil {
				return nil, fmt.Errorf("project closeout: invalid reviewed delivery files")
			}
		case base.NonfileDigest != "" && run != nil:
			sources := projectNonfileCandidates(ctx, store, task.ID, run.ID)
			if projectNonfileDigest(sources) != base.NonfileDigest {
				return nil, fmt.Errorf("project closeout: reviewed non-file evidence changed")
			}
			for _, s := range sources {
				items = append(items, AcceptanceItemInput{NodeID: s.NodeID, Text: "已复核的非文件交付", EvidenceClass: AcceptanceIndependentVerification, EvidenceRef: s.Reference})
			}
		}
	}
	if len(items) == 0 && len(paths) == 0 && (status == "passed" || !base.Git) && run != nil && run.Graph.Completion != nil {
		for _, req := range run.Graph.Completion.Requirements {
			if req.Kind == CompletionKindFileExists && req.Path != "" {
				paths = append(paths, req.Path)
			}
		}
	}
	sort.Strings(paths)
	for i, p := range paths {
		if p == "" || filepath.IsAbs(p) || filepath.Clean(p) != p || !filepath.IsLocal(p) || i > 0 && p == paths[i-1] {
			return nil, fmt.Errorf("project closeout: invalid delivery path %q", p)
		}
		items = append(items, AcceptanceItemInput{Text: "交付文件：" + p, EvidenceClass: AcceptanceArtifact, EvidenceRef: p})
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("project closeout: missing reviewed delivery files or reviewed non-file evidence; declare file_exists or record acceptance evidence")
	}
	return items, nil
}

func projectCompletionItemsHash(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, items []AcceptanceItemInput) (string, error) {
	h := sha256.New()
	b, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	_, _ = h.Write(b)
	var rows []RunflowNode
	if run != nil {
		rows, err = store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return "", err
		}
	}
	for _, item := range items {
		if item.EvidenceClass != AcceptanceArtifact {
			continue
		}
		roots, err := completionWorkspaceRoots(ctx, svc, store, task, rows, nil, item.NodeID)
		if err != nil {
			return "", err
		}
		candidates := []completionRoot{{path: roots.primary}}
		if item.NodeID == "" {
			for _, v := range roots.allowed {
				if v.label == "项目根" {
					candidates = append(candidates, v)
				}
			}
		}
		roots.allowed = candidates
		full, _, err := completionResolveEvidence(roots, item.EvidenceRef, item.NodeID)
		if err != nil {
			return "", err
		}
		var root, rel string
		for _, candidate := range candidates {
			r, e := filepath.Rel(candidate.path, full)
			if e == nil && filepath.IsLocal(r) {
				root, rel = candidate.path, r
				break
			}
		}
		if root == "" {
			return "", fmt.Errorf("project closeout: artifact outside workspace: %s", item.EvidenceRef)
		}
		target, err := resolveRouterReadRoot(&RouterReadBoundary{}, RouterReadAuthorization{RootID: task.RootID, TaskID: task.ID, RootPath: root})
		if err != nil {
			return "", err
		}
		resolved, err := target.resolvePath(rel, routerReadResolveOptions{requireRegular: true})
		if err != nil || resolved.Rel != rel {
			return "", fmt.Errorf("project closeout: invalid artifact %q", item.EvidenceRef)
		}
		f, stat, err := openRouterReadBoundFile(resolved)
		if err != nil {
			return "", err
		}
		sum := sha256.New()
		n, err := io.Copy(sum, f)
		_ = f.Close()
		if err != nil || n != stat.Size() {
			return "", fmt.Errorf("project closeout: artifact changed while reading %q", item.EvidenceRef)
		}
		_, _ = h.Write([]byte(projectIntakeDigest([]string{root, rel})))
		_, _ = h.Write(sum.Sum(nil))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func projectCompletionScopeMatches(items []AcceptanceItemInput, base ProjectDeliveryBaseline) bool {
	encoded := base.DeliveryFiles
	if base.DirectFiles != "" {
		encoded = base.DirectFiles
	}
	if encoded == "" {
		if base.NonfileDigest != "" {
			for _, item := range items {
				if item.EvidenceClass != AcceptanceIndependentVerification {
					return false
				}
			}
		}
		return true
	}
	paths := directReviewFiles(encoded)
	if len(paths) == 0 {
		return false
	}
	expected := map[string]bool{}
	for _, p := range paths {
		expected[p] = true
	}
	seen := map[string]bool{}
	for _, item := range items {
		if item.NodeID != "" || item.EvidenceClass != AcceptanceArtifact || !expected[item.EvidenceRef] {
			return false
		}
		seen[item.EvidenceRef] = true
	}
	return len(seen) == len(expected)
}

// Only extend a matching subset. Existing rows retain their description,
// rework count and original timestamps. Never silently discard a manual item.
func projectCompletionList(ctx context.Context, store *TaskStore, task Task, run *Runflow, review ProjectDeliveryReview, saved []AcceptanceItem) ([]AcceptanceItemInput, error) {
	var items []AcceptanceItemInput
	for _, v := range saved {
		items = append(items, AcceptanceItemInput{NodeID: v.NodeID, Text: v.Text, EvidenceClass: v.EvidenceClass, EvidenceRef: v.EvidenceRef})
	}
	if len(items) == 0 {
		return projectCompletionItems(ctx, store, task, run, review.Baseline, review.Status)
	}
	if review.Status != "passed" || review.Baseline.DeliveryFiles == "" || projectCompletionScopeMatches(items, review.Baseline) {
		return items, nil
	}
	delivery, err := projectCompletionItems(ctx, store, task, run, review.Baseline, review.Status)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, v := range items {
		seen[v.EvidenceRef] = true
	}
	for _, v := range delivery {
		if !seen[v.EvidenceRef] {
			items = append(items, v)
		}
	}
	if !projectCompletionScopeMatches(items, review.Baseline) {
		return nil, fmt.Errorf("project closeout: existing evidence outside reviewed scope; replace with project_record_acceptance using %s", review.Baseline.DeliveryFiles)
	}
	return items, nil
}

// projectCloseoutTierItems collects every delivery declaration the tier is
// derived from: contract file paths, already registered items and the items
// proposed in this action. Only these server-side facts classify the closeout.
func projectCloseoutTierItems(run *Runflow, saved []AcceptanceItem, proposed []AcceptanceItemInput) []AcceptanceItemInput {
	out := append([]AcceptanceItemInput(nil), proposed...)
	for _, v := range saved {
		out = append(out, AcceptanceItemInput{NodeID: v.NodeID, Text: v.Text, EvidenceClass: v.EvidenceClass, EvidenceRef: v.EvidenceRef})
	}
	if run != nil && run.Graph.Completion != nil {
		for _, req := range run.Graph.Completion.Requirements {
			if req.Kind == CompletionKindFileExists && req.Path != "" {
				out = append(out, AcceptanceItemInput{Text: req.Path, EvidenceClass: AcceptanceArtifact, EvidenceRef: req.Path})
			}
		}
	}
	return out
}

// projectRoutineCompletionItems derives the delivery list for an
// owner-verified closeout: registered items plus contract-declared files.
// There is no reviewed-delivery scope on this path, so validity comes from the
// same machine checks every other class goes through.
func projectRoutineCompletionItems(run *Runflow, saved []AcceptanceItem) ([]AcceptanceItemInput, error) {
	items := make([]AcceptanceItemInput, 0, len(saved))
	seen := map[string]bool{}
	for _, v := range saved {
		items = append(items, AcceptanceItemInput{NodeID: v.NodeID, Text: v.Text, EvidenceClass: v.EvidenceClass, EvidenceRef: v.EvidenceRef})
		seen[v.EvidenceRef] = true
	}
	if run != nil && run.Graph.Completion != nil {
		for _, req := range run.Graph.Completion.Requirements {
			if req.Kind != CompletionKindFileExists || req.Path == "" || seen[req.Path] {
				continue
			}
			p := req.Path
			if filepath.IsAbs(p) || filepath.Clean(p) != p || !filepath.IsLocal(p) {
				return nil, fmt.Errorf("project closeout: invalid delivery path %q", p)
			}
			seen[p] = true
			items = append(items, AcceptanceItemInput{Text: "交付文件：" + p, EvidenceClass: AcceptanceArtifact, EvidenceRef: p})
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("project closeout: missing delivery evidence; register acceptance items or declare file_exists")
	}
	return items, nil
}

func (r *projectActionResume) prepareProjectCompletion(ctx context.Context, p projectCloseoutProposal, task Task, run *Runflow) error {
	saved, err := r.store.ListAcceptanceItems(ctx, task.ID, p.Args.RunID)
	if err != nil {
		return err
	}
	review, err := r.svc.ProjectDeliveryReviewStatus(ctx, task.RootID, task.ID, p.Args.RunID)
	if err != nil {
		return err
	}
	prior, err := lastOwnerReceipt(ctx, r.store, task.ID, p.Args.RunID)
	if err != nil {
		return err
	}
	routine := false
	if prior.decision == nil {
		_, routine, err = projectRoutineCloseoutAllowed(ctx, r.svc, r.store, task, run, review, p.Args.Items, saved)
		if err != nil {
			return err
		}
	}
	var items []AcceptanceItemInput
	if prior.decision != nil {
		items, err = projectRoutineCompletionItems(nil, saved)
	} else if routine {
		items, err = projectRoutineCompletionItems(run, saved)
	} else {
		items, err = projectCompletionList(ctx, r.store, task, run, review, saved)
	}
	if err != nil {
		return err
	}
	if len(items) > len(saved) {
		hash, err := projectCompletionItemsHash(ctx, r.svc, r.store, task, run, items)
		if err != nil {
			return err
		}
		if !strings.HasSuffix(p.Stamp, ":"+hash) {
			return fmt.Errorf("completion evidence changed before registration")
		}
		if err = r.store.extendProjectAcceptance(ctx, task.ID, p.Args.RunID, saved, items); err != nil {
			return err
		}
	}
	_, _, stamp, err := checkProjectCloseout(ctx, r.svc, r.store, p.Ref.RootID, p.Kind, p.Args)
	if err != nil {
		return err
	}
	if stamp != p.Stamp {
		return fmt.Errorf("completion evidence changed after claim")
	}
	return nil
}
