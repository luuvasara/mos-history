package main

// Writing to a sleeping hard disk spins it up. Before the history file is read
// or written, the disks behind its folder are asked for their power state with
// CHECK POWER MODE (hdparm -C), which does not spin a disk up. Which disks those
// are is read from the kernel's tables in memory; nothing is read from the pool.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type mount struct{ source, point, fstype string }

func mounts() ([]mount, error) {
	b, err := os.ReadFile(proc("mounts"))
	if err != nil {
		return nil, err
	}
	var out []mount
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 {
			out = append(out, mount{unescape(f[0]), unescape(f[1]), f[2]})
		}
	}
	return out, nil
}

var octal = regexp.MustCompile(`\\[0-7]{3}`)

func unescape(s string) string {
	return octal.ReplaceAllStringFunc(s, func(m string) string {
		return string([]byte{(m[1]-'0')<<6 | (m[2]-'0')<<3 | (m[3] - '0')})
	})
}

// mountOf is the pool mount a folder lies on: the deepest mount above it that
// is inside /mnt. Without one the folder would be in memory and lost at a restart.
func mountOf(dir string, list []mount) (mount, error) {
	var best mount
	for _, m := range list {
		if strings.HasPrefix(m.point, mntDir+"/") && (dir == m.point || strings.HasPrefix(dir, m.point+"/")) && len(m.point) >= len(best.point) {
			best = m
		}
	}
	// autofs is a mount that happens when touched: it must not be touched.
	if best.point == "" || best.fstype == "autofs" {
		return best, fmt.Errorf("no pool is mounted at %s", dir)
	}
	return best, nil
}

var errUnknown = errors.New("cannot tell")

// blocks follows a block device down to the disks it is made of.
func blocks(dev string, depth int) ([]string, error) {
	if real, err := filepath.EvalSymlinks(dev); err == nil {
		dev = real
	}
	name := filepath.Base(dev)
	class := sysfs("class", "block", name)
	real, err := filepath.EvalSymlinks(class)
	if err != nil || depth > 4 {
		return nil, errUnknown
	}
	if _, err := os.Stat(filepath.Join(real, "partition")); err == nil {
		return blocks(filepath.Join(devDir, filepath.Base(filepath.Dir(real))), depth+1)
	}
	slaves, err := os.ReadDir(filepath.Join(real, "slaves"))
	if err == nil && len(slaves) > 0 {
		var out []string
		for _, s := range slaves {
			d, err := blocks(filepath.Join(devDir, s.Name()), depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, d...)
		}
		return out, nil
	}
	for _, p := range []string{"sd", "hd", "nvme", "vd", "xvd", "mmcblk"} {
		if strings.HasPrefix(name, p) {
			return []string{name}, nil
		}
	}
	// A NonRAID device, a loop device: what is under it is not told here.
	return nil, errUnknown
}

// disksOf is every disk a write to this mount could touch, or errUnknown.
func disksOf(m mount, list []mount, depth int) ([]string, error) {
	switch {
	case m.fstype == "tmpfs" || m.fstype == "ramfs":
		return nil, nil
	case m.fstype == "zfs":
		pool, _, _ := strings.Cut(m.source, "/")
		out, err := command(10*time.Second, "zpool", "list", "-v", "-H", "-P", pool)
		if err != nil {
			return nil, errUnknown
		}
		var all []string
		for _, f := range strings.Fields(out) {
			if strings.HasPrefix(f, devDir+"/") {
				d, err := blocks(f, 0)
				if err != nil {
					return nil, err
				}
				all = append(all, d...)
			}
		}
		if len(all) == 0 {
			return nil, errUnknown
		}
		return all, nil
	case strings.HasPrefix(m.fstype, "fuse"):
		// A mergerfs pool of MOS: its disks are mounted under /var/mergerfs/NAME.
		prefix := filepath.Join(branchDir, filepath.Base(m.point)) + "/"
		var all []string
		for _, b := range list {
			if depth == 0 && strings.HasPrefix(b.point, prefix) {
				d, err := disksOf(b, list, 1)
				if err != nil {
					return nil, err
				}
				all = append(all, d...)
			}
		}
		if len(all) == 0 {
			return nil, errUnknown
		}
		return all, nil
	case m.fstype == "btrfs":
		base := filepath.Base(m.source)
		if real, err := filepath.EvalSymlinks(m.source); err == nil {
			base = filepath.Base(real)
		}
		found, _ := filepath.Glob(sysfs("fs", "btrfs", "*", "devices", base))
		if len(found) != 1 {
			return nil, errUnknown
		}
		members, err := os.ReadDir(filepath.Dir(found[0]))
		if err != nil {
			return nil, errUnknown
		}
		var all []string
		for _, e := range members {
			d, err := blocks(filepath.Join(devDir, e.Name()), 0)
			if err != nil {
				return nil, err
			}
			all = append(all, d...)
		}
		return all, nil
	case strings.HasPrefix(m.source, devDir+"/"):
		return blocks(m.source, 0)
	}
	return nil, errUnknown
}

func sysValue(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// spins: a hard disk that can be spun down. Flash, NVMe and virtual disks cannot.
func spins(disk string) bool {
	if !strings.HasPrefix(disk, "sd") && !strings.HasPrefix(disk, "hd") {
		return false
	}
	return sysValue(sysfs("class", "block", disk, "queue", "rotational")) != "0" &&
		sysValue(sysfs("class", "block", disk, "removable")) != "1"
}

const (
	stateUnknown = iota
	stateAwake
	stateAsleep
)

// power asks one disk. hdparm 9.65 prints one of standby, NVcache_spindown,
// NVcache_spinup, idle, active/idle or unknown (hdparm.c, "drive state is"; its
// manual also names sleeping). A disk or USB bridge that does not carry out the
// command can still end with "standby" and exit 0, because registers it never
// filled read as zero. Only a complaint on stderr tells them apart, ex. "SG_IO:
// bad/missing sense data" (sgio.c), so no answer counts that comes with one.
//
// Measured on one sleeping SATA disk on one controller: hdparm -C did not wake
// it and did not change its counters in /proc/diskstats; a read did both.
func power(disk string) int {
	var complaint bytes.Buffer
	out, err := commandErr(&complaint, 10*time.Second, "hdparm", "-C", filepath.Join(devDir, disk))
	if err != nil || len(bytes.TrimSpace(complaint.Bytes())) > 0 {
		return stateUnknown
	}
	_, state, _ := strings.Cut(out, "drive state is:")
	switch strings.TrimSpace(state) {
	case "active/idle", "idle", "NVcache_spinup":
		return stateAwake
	case "standby", "sleeping", "NVcache_spindown":
		return stateAsleep
	}
	return stateUnknown
}

// diskUse tells from the kernel's counters which disks were in use between the
// last two looks. No command goes to a disk for it.
type diskUse struct {
	count map[string]uint64
	busy  map[string]bool
	quiet float64 // until this uptime the counts may be this program's own
}

// settle is how long after our own reading or writing the counters are not
// taken as use: file systems write their logs some seconds later.
const settle = 90

func (u *diskUse) observe(up float64) {
	// A sampler that has just started may follow one that has just saved.
	if u.quiet == 0 {
		u.quiet = up + settle
	}
	b, err := os.ReadFile(proc("diskstats"))
	u.busy = map[string]bool{}
	if err != nil {
		u.count = nil
		return
	}
	count := map[string]uint64{}
	for _, line := range strings.Split(string(b), "\n") {
		// major minor name reads . . . writes
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		reads, err1 := strconv.ParseUint(f[3], 10, 64)
		writes, err2 := strconv.ParseUint(f[7], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		count[f[2]] = reads + writes
		if old, ok := u.count[f[2]]; ok && up >= u.quiet && reads+writes != old {
			u.busy[f[2]] = true
		}
	}
	u.count = count
}

func (u *diskUse) ours(up float64) {
	u.quiet, u.busy = up+settle, nil
}

// waiting is why a disk is left alone.
type waiting struct {
	disk   string
	asleep bool
}

func (w waiting) Error() string {
	if w.asleep {
		return fmt.Sprintf("waiting: disk %s is asleep, and writing would wake it", w.disk)
	}
	return fmt.Sprintf("waiting: disk %s does not tell whether it sleeps; it is saved when the disk is in use", w.disk)
}

// allAwake says why the folder's pool must be left alone now, or nil. busy are
// the disks that others have used since the last look: such a disk is awake,
// whether it does not tell its state or even says that it sleeps. Every disk
// of the pool has to pass: one that tells nothing is not taken to be awake
// because another one is.
func allAwake(dir string, busy map[string]bool) error {
	list, err := mounts()
	if err != nil {
		return err
	}
	m, err := mountOf(dir, list)
	if err != nil {
		return err
	}
	disks, err := disksOf(m, list, 0)
	if err != nil {
		// Not known which disks: then it holds for all of the server's hard disks.
		all, rerr := os.ReadDir(sysfs("class", "block"))
		if rerr != nil {
			return rerr
		}
		disks = nil
		for _, e := range all {
			if _, perr := os.Stat(sysfs("class", "block", e.Name(), "partition")); perr != nil {
				disks = append(disks, e.Name())
			}
		}
	}
	slices.Sort(disks)
	var unknown error
	for _, d := range slices.Compact(disks) {
		if !spins(d) {
			continue
		}
		switch power(d) {
		case stateAsleep:
			// One disk asleep outweighs any that do not tell.
			if !busy[d] {
				return waiting{d, true}
			}
		case stateUnknown:
			if unknown == nil && !busy[d] {
				unknown = waiting{disk: d}
			}
		}
	}
	return unknown
}

func command(timeout time.Duration, name string, args ...string) (string, error) {
	return commandErr(nil, timeout, name, args...)
}

// commandErr also collects what the program says on stderr.
func commandErr(stderr io.Writer, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	cmd.Stderr = stderr
	out, err := cmd.Output()
	return string(out), err
}
