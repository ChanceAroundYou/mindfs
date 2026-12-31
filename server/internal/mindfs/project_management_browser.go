package mindfs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type projectDOMBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (w *projectDOMBuffer) Write(b []byte) (int, error) {
	n := len(b)
	if room := (256 << 10) - w.buf.Len(); n > room {
		b = b[:room]
		w.truncated = true
	}
	_, _ = w.buf.Write(b)
	return n, nil
}

// Only committed static pages in the supplied export are visible to the
// renderer. It gets neither host profiles nor sockets nor an external network.
func runProjectBrowser(ctx context.Context, dir string) (map[string]any, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	browsers, _ := filepath.Glob(filepath.Join(home, ".cache/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell"))
	if len(browsers) == 0 {
		return nil, errors.New("BROWSER_UNAVAILABLE: Playwright headless shell required")
	}
	exe := filepath.Dir(browsers[len(browsers)-1])
	page := ""
	for _, p := range []string{"web/dist/index.html", "dist/index.html", "index.html"} {
		if st, e := os.Lstat(filepath.Join(dir, p)); e == nil && st.Mode().IsRegular() {
			page = p
			break
		}
	}
	if page == "" {
		return nil, errors.New("BROWSER_NO_STATIC_ENTRY: committed index.html required")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/prlimit", "--cpu=12", "--fsize=536870912", "--nofile=512", "--", "/usr/bin/bwrap",
		"--unshare-all", "--new-session", "--die-with-parent", "--clearenv", "--setenv", "HOME", "/tmp",
		"--ro-bind", "/usr/lib", "/usr/lib", "--ro-bind", "/usr/lib64", "/usr/lib64", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64",
		"--ro-bind", "/etc/fonts", "/etc/fonts", "--ro-bind", "/usr/share/fonts", "/usr/share/fonts", "--dev", "/dev", "--size", "67108864", "--tmpfs", "/tmp",
		"--ro-bind", exe, "/browser", "--ro-bind", dir, "/site", "--symlink", "/browser/chrome-headless-shell", "/proc/self/exe", "--chdir", "/site",
		"/browser/chrome-headless-shell", "--single-process", "--no-zygote", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage", "--disable-background-networking", "--virtual-time-budget=3000", "--dump-dom", "file:///site/"+page)
	cmd.Env = []string{}
	cmd.WaitDelay = time.Second
	var dom projectDOMBuffer
	cmd.Stdout = &dom
	if err := cmd.Run(); err != nil {
		return nil, errors.New("BROWSER_RENDER_UNAVAILABLE: " + err.Error())
	}
	if !strings.Contains(dom.buf.String(), "<html") {
		return nil, errors.New("BROWSER_EMPTY_DOM")
	}
	clean, redacted := redactRouterReadContent(dom.buf.String())
	excerpt, cut := truncateRouterReadContent(clean, 4096)
	return map[string]any{"page": page, "dom": excerpt, "redacted": redacted, "truncated": cut || dom.truncated, "state": "rendered", "network": "offline"}, nil
}
