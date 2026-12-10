package types

// ModelReport is the harness's own account of a finished turn's models. It is
// consumed by one-shot dispatch to rebuild the legacy receipt semantics:
// SelectedModel is the selector the harness acknowledged, ReportedModel is the
// model the provider/gateway actually served (they differ when a gateway
// rewrites the request).
type ModelReport struct {
	SelectedModel       string
	SelectedModelSource string
	ReportedModel       string
	ReportedModelSource string
}

// ModelReporter is implemented by sessions that can expose a ModelReport after
// a turn. It is optional: sessions without it keep the recorded-model receipt.
type ModelReporter interface {
	ModelReport() ModelReport
}
