package api

import "mindfs/server/internal/api/usecase"

// SetRuntimeContext records this account's node-level runtime context. The
// workspace manager sets it once per account at build time; usecase.Service
// reads it through the optional RuntimeContext seam so every ad-hoc Service
// construction shares the same values.
func (s *AppContext) SetRuntimeContext(cfg usecase.RuntimeContextConfig, userID string) {
	s.runtimeContext = cfg
	s.runtimeUserID = userID
}

// RuntimeContext implements usecase's optional runtime config provider.
func (s *AppContext) RuntimeContext() usecase.RuntimeContextConfig {
	return s.runtimeContext
}

// RuntimeUserID implements usecase's optional account provider.
func (s *AppContext) RuntimeUserID() string {
	return s.runtimeUserID
}
