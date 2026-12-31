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
	return managedFile(ctx, l.workspaceRoot, name, content, fileUpsert, l.CheckActive, func(publish func() error) error {
		// Serialise the atomic publication itself with Release and Revoke.
		l.gate.mu.Lock()
		defer l.gate.mu.Unlock()
		if l.released || l.delegation.revoked || !l.writer {
			return ErrWorkerBoundaryRevoked
		}
		return publish()
	})
}

// ManagedTextFile confines the operation to one regular file on the same mount.
// publish must check the current binding and writer while committing the rename.
func ManagedTextFile(ctx context.Context, root, name string, content *string, check func() error, publish func(func() error) error) (string, error) {
	if err := ValidateWorkerFiles([]string{name}); err != nil {
		return "", err
	}
	if check == nil || content != nil && (publish == nil || len(*content) > maxWorkerFile || !utf8.ValidString(*content)) {
		return "", ErrWorkerBoundaryInvalid
	}
	if err := check(); err != nil {
		return "", err
	}
	return managedFile(ctx, root, name, content, fileReplace, check, publish)
}

// CreateManagedTextFile publishes a new regular file without replacing an
// existing name, including one created between validation and publication.
func CreateManagedTextFile(ctx context.Context, root, name string, content *string, check func() error, publish func(func() error) error) (string, error) {
	if err := ValidateWorkerFiles([]string{name}); err != nil {
		return "", err
	}
	if content == nil || check == nil || publish == nil || len(*content) > maxWorkerFile || !utf8.ValidString(*content) {
		return "", ErrWorkerBoundaryInvalid
	}
	if err := check(); err != nil {
		return "", err
	}
	return managedFile(ctx, root, name, content, fileCreate, check, publish)
}

type managedFileMode uint8

const (
	fileUpsert managedFileMode = iota
	fileReplace
	fileCreate
)

func managedFile(ctx context.Context, workspaceRoot, name string, content *string, operation managedFileMode, check func() error, publish func(func() error) error) (string, error) {
	existing := operation == fileReplace
	root, err := unix.Open(workspaceRoot, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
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
		if operation == fileCreate {
			return "", os.ErrExist
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || (existing && st.Mode&0111 != 0) {
			return "", ErrWorkerWorkspaceOutside
		}
		mode = uint32(st.Mode) & 0777
	} else if !errors.Is(err, unix.ENOENT) || content == nil || existing {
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
		if unix.Fstat(fd, &actual) != nil || actual.Dev != st.Dev || actual.Ino != st.Ino || actual.Nlink != 1 || (existing && actual.Mode&0111 != 0) {
			return "", ErrWorkerWorkspaceOutside
		}
		data, err := io.ReadAll(io.LimitReader(f, maxWorkerFile+1))
		if err != nil {
			return "", err
		}
		if len(data) > maxWorkerFile || !utf8.Valid(data) {
			return "", errors.New("worker file not bounded UTF-8 text")
		}
		if err = check(); err != nil {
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
	if existing {
		var tmpInfo unix.Stat_t
		if unix.Fstat(fd, &tmpInfo) != nil || tmpInfo.Uid != st.Uid || tmpInfo.Gid != st.Gid || st.Mode&07000 != 0 || unix.Fchmod(fd, mode) != nil {
			_ = f.Close()
			return "", ErrWorkerWorkspaceOutside
		}
	}
	if _, err = f.WriteString(*content); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return "", errors.Join(err, closeErr)
	}
	err = publish(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if existing {
			var now unix.Stat_t
			if unix.Fstatat(dir, file, &now, unix.AT_SYMLINK_NOFOLLOW) != nil || now.Dev != st.Dev || now.Ino != st.Ino || now.Ctim != st.Ctim || now.Nlink != 1 {
				return ErrWorkerWorkspaceOutside
			}
		}
		if operation == fileCreate {
			return unix.Renameat2(dir, tmp, dir, file, unix.RENAME_NOREPLACE)
		}
		return unix.Renameat(dir, tmp, dir, file)
	})
	if err != nil {
		return "", err
	}
	return "published", nil
}
