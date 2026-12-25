package types

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

func (l *WorkerLease) fileOperation(ctx context.Context, name string, content *string) (string, error) {
	root, err := unix.Open(l.workspaceRoot, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer unix.Close(root)
	dir, err := unix.Openat2(root, path.Dir(name), &unix.OpenHow{Flags: unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return "", err
	}
	defer unix.Close(dir)
	file := path.Base(name)
	var st unix.Stat_t
	err = unix.Fstatat(dir, file, &st, unix.AT_SYMLINK_NOFOLLOW)
	mode := uint32(0600)
	if err == nil {
		if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
			return "", ErrWorkerWorkspaceOutside
		}
		mode = uint32(st.Mode) & 0777
	} else if !errors.Is(err, unix.ENOENT) || content == nil {
		return "", err
	}
	if content == nil {
		fd, err := unix.Openat(dir, file, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return "", err
		}
		f := os.NewFile(uintptr(fd), file)
		defer f.Close()
		var actual unix.Stat_t
		if unix.Fstat(fd, &actual) != nil || actual.Dev != st.Dev || actual.Ino != st.Ino || actual.Nlink != 1 {
			return "", ErrWorkerWorkspaceOutside
		}
		data, err := io.ReadAll(io.LimitReader(f, maxWorkerFile+1))
		if err != nil {
			return "", err
		}
		if len(data) > maxWorkerFile || !utf8.Valid(data) {
			return "", errors.New("worker file not bounded UTF-8 text")
		}
		if err = l.CheckActive(); err != nil {
			return "", err
		}
		if err = ctx.Err(); err != nil {
			return "", err
		}
		return string(data), nil
	}
	tmp := ".mindfs-write-" + rand.Text()
	fd, err := unix.Openat(dir, tmp, unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_WRONLY, mode)
	if err != nil {
		return "", err
	}
	defer unix.Unlinkat(dir, tmp, 0)
	f := os.NewFile(uintptr(fd), tmp)
	if _, err = f.WriteString(*content); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return "", errors.Join(err, closeErr)
	}
	// Serialise the atomic publication itself with Release and Revoke.
	l.gate.mu.Lock()
	defer l.gate.mu.Unlock()
	if l.released || l.delegation.revoked || !l.writer {
		return "", ErrWorkerBoundaryRevoked
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = unix.Renameat(dir, tmp, dir, file); err != nil {
		return "", err
	}
	return "published", nil
}
