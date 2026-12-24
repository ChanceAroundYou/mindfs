package fold

import "testing"

// Window provenance must identify which layer supplied the value, while
// keeping the existing effective-window precedence intact.
func TestWindowResolutionTracksSource(t *testing.T) {
	windows := &windowAdapter{window: 272000}
	cfg := Config{Mode: ModeOn, WindowTokens: 300000}.Normalized()
	eng := NewEngine(cfg, windows, nil, nil)

	got := eng.ResolveWindow(Request{WindowTokens: 475000}, "m")
	if got.Tokens != 475000 || got.Source != WindowSourceObserved {
		t.Fatalf("request window = %+v, want observed 475000", got)
	}

	got = eng.ResolveWindow(Request{}, "m")
	if got.Tokens != 300000 || got.Source != WindowSourceConfig {
		t.Fatalf("configured window = %+v, want config 300000", got)
	}

	cfg.WindowTokens = 0
	eng = NewEngine(cfg, windows, nil, nil)
	got = eng.ResolveWindow(Request{}, "m")
	if got.Tokens != 272000 || got.Source != WindowSourceAdapter {
		t.Fatalf("adapter window = %+v, want adapter 272000", got)
	}

	if got := eng.ResolveWindow(Request{WindowTokens: -1}, "m"); got.Tokens != 272000 || got.Source != WindowSourceAdapter {
		t.Fatalf("invalid observed window leaked into resolution: %+v", got)
	}
}

type windowAdapter struct {
	fakeAdapter
	window int
}

func (w *windowAdapter) Window(string) int { return w.window }

type harnessWindowAdapter struct {
	windowAdapter
	name string
}

func (w *harnessWindowAdapter) Name() string { return w.name }

func TestHarnessWindowContract(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{{"anthropic", 200000}, {"responses", 258400}} {
		a := &harnessWindowAdapter{name: tc.name}
		a.window = 272000
		e := NewEngine(Config{}, a, nil, nil)
		for _, tt := range []struct {
			request Request
			config  int
			want    WindowResolution
		}{
			{Request{WindowTokens: 475000, ContextWindowTokens: 400000}, 300000, WindowResolution{475000, WindowSourceObserved}},
			{Request{WindowTokens: -1, ContextWindowTokens: 400000}, 300000, WindowResolution{400000, WindowSourceContext}},
			{Request{ContextWindowTokens: -1}, 300000, WindowResolution{300000, WindowSourceConfig}},
			{Request{}, 0, WindowResolution{tc.want, WindowSourceFallback}},
		} {
			e.cfg.WindowTokens = tt.config
			if got := e.ResolveWindow(tt.request, "arbitrary"); got != tt.want || e.effectiveWindow(tt.request, "arbitrary") != tt.want.Tokens {
				t.Fatalf("%s: got %+v want %+v", tc.name, got, tt.want)
			}
		}
	}
}
