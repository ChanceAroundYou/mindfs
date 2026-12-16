package kanban

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// generateWorkerID generates a unique Worker ID.
func generateWorkerID() string {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		panic(fmt.Sprintf("generate worker id: %v", err))
	}
	return "worker-" + hex.EncodeToString(bytes)
}