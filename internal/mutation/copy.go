package mutation

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
)

// Errors of a copy.
var (
	// ErrIntoItself is a folder copied into itself, a/ to a/b/: the copy
	// would read the folder it writes to, and run until the disk is full.
	ErrIntoItself = errors.New("cannot copy a folder into itself")
	// ErrNotCopied is a pipe, socket or device: reading a pipe can wait
	// forever, and what a device would give is not a file.
	ErrNotCopied = errors.New("only files, folders and links are copied")
)

// CleanupError reports a staged path that could not be removed.
type CleanupError struct {
	Path string
	Err  error
}

func (e *CleanupError) Error() string {
	return fmt.Sprintf("cannot remove staged path %q: %v", e.Path, e.Err)
}
func (e *CleanupError) Unwrap() error { return e.Err }

// Progress is what a running Apply has copied so far: entries (files,
// folders, links) and bytes. Apply adds to it; another goroutine, the
// interface's, reads it while it waits. Atomic counters, not a callback:
// the copy never waits for whoever watches, and a watcher reads the latest
// numbers whenever it looks.
type Progress struct {
	Entries atomic.Int64
	Bytes   atomic.Int64
}

// copyChunk is how much of a file is copied between two looks at the
// context and the progress: a 5 GB file is stopped within a chunk, and
// shows it moving. Chunks through io.CopyN keep the kernel's own copy
// (copy_file_range on Linux), as io.LimitedReader over a file is
// unwrapped for it; a reader that counted every Read would lose it.
const copyChunk = 4 << 20

// copying is one copy: its context, to stop it, and where it counts.
type copying struct {
	ctx  context.Context
	prog *Progress // nil: nobody watches
}

func (c copying) count(entries, bytes int64) {
	if c.prog != nil {
		c.prog.Entries.Add(entries)
		c.prog.Bytes.Add(bytes)
	}
}

// copyEntry copies src to dst, which is not there: a file, a folder with
// all it holds, or a link as a link, never what it points to (a link to
// the home would copy the home). Modes and times are kept, as Finder
// keeps them.
//
// The copy is made under a hidden temporary name beside dst and renamed
// to dst only once whole: stopped halfway (no room, no permission), it is
// removed, and dst never holds half a copy. So is a copy stopped by ctx.
func copyEntry(ctx context.Context, src, tmp, dst string, prog *Progress) (FileStamp, error) {
	if err := stageCopy(ctx, src, tmp, dst, prog); err != nil {
		return FileStamp{}, err
	}
	proof, err := stamp(tmp)
	if err == nil {
		err = publishStaged(ctx, tmp, dst)
	}
	if err != nil {
		err = discardAfter(tmp, err)
	}
	return proof, err
}

func stageCopy(ctx context.Context, src, tmp, dst string, prog *Progress) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // the user's own folders: their umask decides
		return err
	}
	if err := (copying{ctx, prog}).tree(src, tmp); err != nil {
		return discardAfter(tmp, err)
	}
	return nil
}

func stagingPath(dst string) string {
	return filepath.Join(filepath.Dir(dst), copyPrefix(os.Getpid())+rand.Text())
}

func publishStaged(ctx context.Context, tmp, dst string) error {
	crashPoint()
	if err := ctx.Err(); err != nil {
		return err
	}
	return noReplace(tmp, dst)
}

// discard removes a copy cut short, whole. Each folder of it was given its
// own mode once done, and a read-only one (0555, as Go's module cache has
// them) cannot be emptied: RemoveAll alone would leave it, and the user a
// hidden .fndr-copy-* told "nothing half copied". So every folder of the
// copy is made the user's to write again first; they are fndr's own.
func discard(tmp string) error {
	_ = filepath.WalkDir(tmp, func(p string, d fs.DirEntry, err error) error { //nolint:errcheck // what cannot be walked, RemoveAll still tries
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) //nolint:errcheck,gosec // ours, going away
		}
		return nil
	})
	if err := os.RemoveAll(tmp); err != nil {
		return &CleanupError{Path: tmp, Err: err}
	}
	return nil
}

func discardAfter(tmp string, cause error) error {
	if err := discard(tmp); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// tree copies src to dst, which is not there, recursively.
func (c copying) tree(src, dst string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch mode := info.Mode(); {
	case mode&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, dst); err != nil {
			return err
		}
		c.count(1, 0)
		return nil
	case mode.IsDir():
		// Writable while it is filled; its own mode once it is.
		if err := os.Mkdir(dst, 0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := c.tree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		if err := os.Chmod(dst, mode.Perm()); err != nil {
			return err
		}
		if err := os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
			return err
		}
		c.count(1, 0)
		return nil
	case mode.IsRegular():
		return c.file(src, dst, info)
	default:
		return fmt.Errorf("%s: %w", filepath.Base(src), ErrNotCopied)
	}
}

// file copies the regular file src, described by info, to dst.
func (c copying) file(src, dst string, info os.FileInfo) error {
	in, err := openSource(src, info)
	if err != nil {
		return err
	}
	defer in.Close()                                                                    //nolint:errcheck // read only
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm()) //nolint:gosec // as above
	if err != nil {
		return err
	}
	if err := c.chunks(out, in); err != nil {
		_ = out.Close() //nolint:errcheck // the copy's error says more
		return err
	}
	if err := out.Close(); err != nil { // a write the disk refused at the end
		return err
	}
	if err := os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	c.count(1, 0)
	return nil
}

// openSource opens src for reading, if it is still the file info, a
// regular one, describes. Swapped since for a named pipe, open would wait for a writer
// for good, deaf to esc: O_NONBLOCK returns at once (on a regular file it
// changes nothing), and the file opened is checked after.
func openSource(src string, info os.FileInfo) (*os.File, error) {
	f, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // the user's own file, chosen in the plan
	if err != nil {
		return nil, err
	}
	now, err := f.Stat()
	if err == nil && !unchanged(info, now) {
		err = fmt.Errorf("%s: changed while copied: %w", filepath.Base(src), ErrNotCopied)
	}
	if err != nil {
		_ = f.Close() //nolint:errcheck // read only, and already failing
		return nil, err
	}
	return f, nil
}

// unchanged reports whether now, the file opened, is still the regular file
// was described. Device and inode alone do not say it: Linux hands a freed
// inode to the next file made, often at once (a pipe made where the file
// was gets the very same number), so the type, size and time are checked
// too. was is read just before the open, so a file that is merely written
// to in between is told apart as well, which is right: half old, half new
// is no copy of either.
func unchanged(was, now os.FileInfo) bool {
	return os.SameFile(was, now) &&
		now.Mode().IsRegular() &&
		now.Size() == was.Size() &&
		now.ModTime().Equal(was.ModTime())
}

// chunks copies in to out a chunk at a time, counting each, and stops
// between two when the context is done.
func (c copying) chunks(out, in *os.File) error {
	for {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		n, err := io.CopyN(out, in, copyChunk)
		c.count(0, n)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
