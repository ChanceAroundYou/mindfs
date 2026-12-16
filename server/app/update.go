package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"mindfs/internal/deploy"
	"mindfs/server/internal/update"
)

type UpdateOptions struct {
	Version  string
	Args     []string
	Progress io.Writer
	// ReleaseBase / RawBase 覆盖更新源基址（config.json 的 update.*）。
	// 零值 = GitHub。
	ReleaseBase string
	RawBase     string
}

type UpdateResult struct {
	CurrentVersion string
	LatestVersion  string
	HasUpdate      bool
	Installed      bool
	Message        string
}

func UpdateNow(ctx context.Context, opts UpdateOptions) (UpdateResult, error) {
	executable, err := os.Executable()
	if err != nil {
		return UpdateResult{}, err
	}
	svc := update.NewService(deploy.ReleaseRepo, opts.Version, executable, opts.Args, 10*time.Minute)
	svc.WithSources(opts.ReleaseBase, opts.RawBase)
	lastMessage := ""
	if opts.Progress != nil {
		svc.AddListener(func(st update.Status) {
			message := strings.TrimSpace(st.Message)
			if message == "" || message == lastMessage {
				return
			}
			switch st.Status {
			case "downloading", "installing", "installed":
				fmt.Fprintln(opts.Progress, message)
				lastMessage = message
			}
		})
	}
	st, err := svc.InstallLatest(ctx)
	result := UpdateResult{
		CurrentVersion: st.CurrentVersion,
		LatestVersion:  st.LatestVersion,
		HasUpdate:      st.HasUpdate,
		Installed:      st.Status == "installed",
		Message:        st.Message,
	}
	if err != nil {
		return result, err
	}
	return result, nil
}
