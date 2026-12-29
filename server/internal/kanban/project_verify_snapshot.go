package kanban

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

type verifyTreeOutput struct{ buf bytes.Buffer }

func (w *verifyTreeOutput) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > 16<<20 {
		return 0, errors.New("Git tree too large")
	}
	return w.buf.Write(p)
}

type verifyTreeFile struct{ name, object, mode string }

// projectVerifySnapshot copies raw blobs from the immutable Git tree. It never
// reads the worktree or applies Git attributes, filters, links, or submodules.
func projectVerifySnapshot(ctx context.Context, repo, commit, dest string) error {
	env := []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "LC_ALL=C"}
	tree := exec.CommandContext(ctx, "/usr/bin/git", "-C", repo, "ls-tree", "-r", "-z", "--full-tree", commit)
	tree.Env = env
	out := &verifyTreeOutput{}
	tree.Stdout = out
	if err := tree.Run(); err != nil {
		return err
	}
	var files []verifyTreeFile
	for _, record := range bytes.Split(out.buf.Bytes(), []byte{0}) {
		if len(record) == 0 {
			continue
		}
		parts := bytes.SplitN(record, []byte{'\t'}, 2)
		if len(parts) != 2 {
			return errors.New("invalid Git tree")
		}
		fields := strings.Fields(string(parts[0]))
		if len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
			return errors.New("snapshot contains a link, submodule, or unsupported entry")
		}
		name := string(parts[1])
		clean := path.Clean(name)
		if name == "" || clean != name || path.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(name, "\\") {
			return errors.New("unsafe Git tree path")
		}
		for _, part := range strings.Split(name, "/") {
			if strings.EqualFold(part, ".git") {
				return errors.New("Git metadata is not allowed in snapshot")
			}
		}
		files = append(files, verifyTreeFile{name, fields[2], fields[0]})
		if len(files) > 100000 {
			return errors.New("Git tree has too many files")
		}
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/git", "-C", repo, "cat-file", "--batch")
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	writeDone := make(chan error, 1)
	go func() {
		var e error
		for _, f := range files {
			if _, e = io.WriteString(stdin, f.object+"\n"); e != nil {
				break
			}
		}
		closeErr := stdin.Close()
		if e == nil {
			e = closeErr
		}
		writeDone <- e
	}()
	reader := bufio.NewReader(stdout)
	var total int64
	for _, f := range files {
		header, e := reader.ReadString('\n')
		if e != nil {
			return e
		}
		if len(header) > 1024 {
			return errors.New("invalid blob header")
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[0] != f.object || fields[1] != "blob" {
			return errors.New("invalid blob identity")
		}
		size, e := strconv.ParseInt(fields[2], 10, 64)
		if e != nil || size < 0 || size > 128<<20 || total+size > 128<<20 {
			return errors.New("snapshot too large")
		}
		total += size
		target := filepath.Join(dest, filepath.FromSlash(f.name))
		if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
			return e
		}
		mode := os.FileMode(0600)
		if f.mode == "100755" {
			mode = 0700
		}
		file, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if e != nil {
			return e
		}
		_, e = io.CopyN(file, reader, size)
		closeErr := file.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		end, e := reader.ReadByte()
		if e != nil || end != '\n' {
			return fmt.Errorf("invalid blob delimiter")
		}
	}
	if err = <-writeDone; err != nil {
		return err
	}
	if err = cmd.Wait(); err != nil {
		done = true
		return err
	}
	done = true
	return nil
}
