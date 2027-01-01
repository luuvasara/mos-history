package main

import (
	"bytes"
	"compress/gzip"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

const (
	fileName = "mos-history.bin"
	// More than a file of 256 full series can be.
	maxFile = 32 << 20
)

type saved struct {
	Version int
	At      int64 // wall time of the save
	Head    [len(levels)]int64
	Series  []*Series
}

func encode(w io.Writer, st *Store, at int64) error {
	out := saved{Version: version, At: at, Head: st.Head}
	for _, s := range st.Series {
		out.Series = append(out.Series, s)
	}
	z := gzip.NewWriter(w)
	if err := gob.NewEncoder(z).Encode(out); err != nil {
		return err
	}
	return z.Close()
}

var errDamaged = errors.New("the history file is damaged")

var errNewer = errors.New("the saved history is from a newer version of History: it is left as it is and nothing is saved here. Update the plugin or choose another folder")

const version = 2

// decode reads a file and refuses one that does not have exactly the shape this
// version writes.
func decode(r io.Reader) (*Store, int64, error) {
	z, err := gzip.NewReader(io.LimitReader(r, maxFile))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", errDamaged, err)
	}
	data, err := io.ReadAll(io.LimitReader(z, maxFile))
	if err != nil {
		// Reading to the end checks gzip's sum.
		return nil, 0, fmt.Errorf("%w: %v", errDamaged, err)
	}
	// The version first: a newer file may not fit this one's shape.
	var head struct{ Version int }
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&head); err != nil {
		return nil, 0, fmt.Errorf("%w: %v", errDamaged, err)
	}
	if head.Version > version {
		return nil, 0, errNewer
	}
	var in saved
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&in); err != nil {
		return nil, 0, fmt.Errorf("%w: %v", errDamaged, err)
	}
	if in.Version != version || len(in.Series) > maxSeries {
		return nil, 0, errDamaged
	}
	st := newStore()
	st.Head = in.Head
	for _, s := range in.Series {
		if s == nil || s.Meta.ID == "" {
			return nil, 0, errDamaged
		}
		for i, l := range levels {
			g := s.Rings[i]
			if int64(len(g.Min)) != l.Slots || int64(len(g.Avg)) != l.Slots || int64(len(g.Max)) != l.Slots {
				return nil, 0, errDamaged
			}
		}
		st.Series[s.Meta.ID] = s
	}
	return st, in.At, nil
}

// openFolder walks to the folder one name at a time and follows no symlink, so
// that a link placed on a pool cannot lead root elsewhere. Missing folders are
// made: the history's own for root alone, those on the way to it with the owner
// and mode of the folder above, so that a share stays usable.
func openFolder(dir string, create bool) (*os.File, error) {
	const flags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open("/", flags, 0)
	if err != nil {
		return nil, err
	}
	names := strings.Split(strings.Trim(dir, "/"), "/")
	for i, name := range names {
		next, err := syscall.Openat(fd, name, flags, 0)
		if errors.Is(err, syscall.ENOENT) && create {
			next, err = makeFolder(fd, name, i == len(names)-1)
		}
		syscall.Close(fd)
		if err != nil {
			if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
				return nil, fmt.Errorf("%s: %q is a link or a file, not a folder", dir, name)
			}
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), dir), nil
}

func makeFolder(parent int, name string, own bool) (int, error) {
	const flags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	err := syscall.Mkdirat(parent, name, 0o700)
	made := err == nil
	if err != nil && !errors.Is(err, syscall.EEXIST) {
		return -1, err
	}
	fd, err := syscall.Openat(parent, name, flags, 0)
	if err != nil || own || !made {
		return fd, err
	}
	var above syscall.Stat_t
	if err = syscall.Fstat(parent, &above); err == nil {
		if err = syscall.Fchown(fd, int(above.Uid), int(above.Gid)); err == nil {
			err = syscall.Fchmod(fd, above.Mode&0o7777)
		}
	}
	if err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

// setAside gives the saved file another name, ex. ".future"; one of each is kept.
func setAside(dir, suffix string) error {
	d, err := openFolder(dir, false)
	if err != nil {
		return err
	}
	defer d.Close()
	return syscall.Renameat(int(d.Fd()), fileName, int(d.Fd()), fileName+suffix)
}

// loadFile gives nil and no error where there is no file yet. A damaged file is
// set aside under another name (one is kept) so that saving can go on.
func loadFile(dir string) (*Store, int64, error) {
	d, err := openFolder(dir, false)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	defer d.Close()
	fd, err := syscall.Openat(int(d.Fd()), fileName, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("%s/%s: %w", dir, fileName, err)
	}
	f := os.NewFile(uintptr(fd), fileName)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	// Only a file this program could have written is read.
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || !info.Mode().IsRegular() || int(stat.Uid) != os.Geteuid() {
		return nil, 0, fmt.Errorf("%s/%s is not a file written by this plugin", dir, fileName)
	}
	st, at, err := decode(f)
	if errors.Is(err, errDamaged) {
		if rerr := syscall.Renameat(int(d.Fd()), fileName, int(d.Fd()), fileName+".damaged"); rerr != nil {
			return nil, 0, fmt.Errorf("%w, and it could not be set aside: %v", err, rerr)
		}
		return nil, 0, fmt.Errorf("%w. It was set aside as %s/%s.damaged and a new history was started", err, dir, fileName)
	}
	return st, at, err
}

// limit lets a test stand in for a disk that fills up while the file is written.
var limit = func(w io.Writer) io.Writer { return w }

// saveFile writes beside the old file and renames, so that a full disk or a
// power cut leaves the old one. keepOld keeps the old one as ".old".
func saveFile(dir string, st *Store, at int64, keepOld bool) (err error) {
	d, err := openFolder(dir, true)
	if err != nil {
		return err
	}
	defer d.Close()
	tmp := fileName + ".tmp"
	if err := syscall.Unlinkat(int(d.Fd()), tmp); err != nil && !errors.Is(err, syscall.ENOENT) {
		return err
	}
	fd, err := syscall.Openat(int(d.Fd()), tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	f := os.NewFile(uintptr(fd), tmp)
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil && !errors.Is(cerr, fs.ErrClosed) {
			err = cerr
		}
		if err != nil {
			syscall.Unlinkat(int(d.Fd()), tmp)
			if errors.Is(err, syscall.ENOSPC) {
				err = fmt.Errorf("%s is full: the history was not saved, the last saved one is still there", dir)
			}
		}
	}()
	if err := encode(limit(f), st, at); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if keepOld {
		if err := syscall.Renameat(int(d.Fd()), fileName, int(d.Fd()), fileName+".old"); err != nil && !errors.Is(err, syscall.ENOENT) {
			return err
		}
	}
	if err := syscall.Renameat(int(d.Fd()), tmp, int(d.Fd()), fileName); err != nil {
		return err
	}
	return d.Sync()
}
