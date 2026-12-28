package app

import (
	"crypto/sha256"
	"encoding/json"

	"fmt"
	"strings"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
)

// CreatedAt 来自目录登记，刷新和改显示名都不变。删除后同名重登不能继承旧试点。
const pilotRootPrefix = "pilot-root-"

func pilotRootInstance(node string, root fs.RootInfo) string {
	raw, _ := json.Marshal([]string{node, root.ID, root.RootPath, root.CreatedAt.UTC().String()})
	return fmt.Sprintf("%s%x", pilotRootPrefix, sha256.Sum256(raw))
}

func pilotRootMatches(node string, root fs.RootInfo, ref controlsync.ProjectRef) bool {
	// 既有映射的实例号由原登记方维护，不重新派生。
	return ref.NodeID == node && ref.RootID == root.ID && (!strings.HasPrefix(ref.RootInstance, pilotRootPrefix) || ref.RootInstance == pilotRootInstance(node, root))
}
