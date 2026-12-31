//go:build !windows

package codexsync

import "os"

func createCompatibilityLink(target, link string) error { return os.Symlink(target, link) }
