package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// uptime is seconds since the kernel started, sleep included. Unlike the clock it never jumps.
func uptime() (float64, error) {
	b, err := os.ReadFile(proc("uptime"))
	if err != nil {
		return 0, err
	}
	first, _, _ := strings.Cut(string(b), " ")
	return strconv.ParseFloat(first, 64)
}

type daemon struct {
	mu      sync.Mutex
	history History
	problem map[string]string // by source
	sample  *sampler
	running map[string]float64 // uptime since each source that has not come back was asked

	settings     Settings
	settingsErr  string
	loadedFrom   string        // the folder whose file was read, "" for none yet
	pastAt       int64         // wall time of the loaded file
	file         map[int64]int // what the longest ring of the file on disk holds
	aheadSince   float64       // uptime since a file from the future was first seen
	busySince    int64         // wall time since the folder is being worked on, 0 when not
	savedAt      int64         // wall time of the last save by this run
	lastTry      float64
	saveState    string
	latest       int64   // wall time by which a waiting save is made, 0 for none
	use          diskUse // which disks are in use
	waitSince    float64 // uptime since a disk that does not tell has been waited for
	waitFor      string  // the folder that wait is about
	loadNote     string
	saving       sync.Mutex
	stopSampling chan struct{}
}

func newDaemon() *daemon {
	return &daemon{history: History{Live: newStore()}, problem: map[string]string{}, sample: newSampler(), running: map[string]float64{}, settings: defaults()}
}

// wallClock is the server's clock; a test can stand in a wrong one.
var wallClock = time.Now

// clocks gives the wall time, the boot time and the difference of the two.
func clocks() (now, up, shift int64, upf float64) {
	upf, err := uptime()
	if err != nil {
		log.Fatalf("no uptime: %v", err)
	}
	now, up = wallClock().Unix(), int64(upf)
	return now, up, now - up, upf
}

// tick reads every source once and files the readings under the moment it began.
func (d *daemon) tick(wait time.Duration) {
	_, up, _, upf := clocks()
	sources := map[string]func() ([]reading, error){
		"processor": d.sample.cpu,
		"memory":    d.sample.memory,
		"network":   func() ([]reading, error) { return d.sample.network(upf) },
		"sensors":   d.sample.sensors,
		"ups":       d.sample.ups,
		"pools":     d.sample.pools,
	}
	var all sync.WaitGroup
	for name, read := range sources {
		d.mu.Lock()
		since, busy := d.running[name]
		if !busy {
			d.running[name] = upf
		} else if upf-since >= 30 {
			d.problem[name] = fmt.Sprintf("no answer for %.0f seconds", upf-since)
		}
		d.mu.Unlock()
		if busy {
			continue
		}
		all.Add(1)
		go func() {
			defer all.Done()
			list, err := read()
			d.mu.Lock()
			defer d.mu.Unlock()
			delete(d.running, name)
			for _, r := range list {
				d.history.Live.Add(r.Meta, r.v, up)
			}
			said := ""
			if err != nil {
				said = err.Error()
			}
			if said != "" && d.problem[name] != said {
				log.Printf("%s: %s", name, said)
			}
			d.problem[name] = said
		}()
	}
	done := make(chan struct{})
	go func() { all.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(wait):
	}
}

func (d *daemon) readSettings() Settings {
	s, err := loadSettings()
	d.mu.Lock()
	defer d.mu.Unlock()
	// What was said about one folder does not hold for another.
	if s.Folder != d.settings.Folder {
		d.loadedFrom, d.loadNote, d.saveState = "", "", ""
		d.savedAt, d.pastAt, d.latest = 0, 0, 0
	}
	d.settings, d.settingsErr = s, ""
	if err != nil {
		d.settingsErr = err.Error()
	}
	return s
}

func (d *daemon) say(state string, latest int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.saveState != state && state != "" {
		log.Print(state)
	}
	d.saveState, d.latest = state, latest
}

// longestWait is how long a disk that does not tell its state is left alone.
const longestWait = 24 * 60 * 60

// mayTouch says whether the folder may be read or written now. force: the user
// asked for it (the button, a stop, an update), so only the mount is checked.
// overdue: a disk that does not tell has been waited for long enough.
func (d *daemon) mayTouch(s Settings, up float64, force bool) (overdue bool, latest int64, err error) {
	if force || s.Anyway {
		list, err := mounts()
		if err != nil {
			return false, 0, err
		}
		_, err = mountOf(s.Folder, list)
		return false, 0, err
	}
	err = allAwake(s.Folder, d.use.busy)
	var w waiting
	if errors.As(err, &w) && !w.asleep {
		if d.waitSince == 0 {
			d.waitSince = up
		}
		left := longestWait - (up - d.waitSince)
		if left <= 0 {
			return true, 0, nil
		}
		now, _, _, _ := clocks()
		return false, now + int64(left), err
	}
	return false, 0, err
}

// clockFloor is a time before this plugin existed: a clock that says so is not set.
const clockFloor = 1_767_225_600 // 1 January 2026

// aheadGrace is how long a file dated ahead of the clock is waited with, as a
// server may start with a wrong clock and set it from the network minutes later.
const aheadGrace = 15 * 60

// load reads the saved history.
func (d *daemon) load(folder string, now int64, up float64) error {
	st, at, err := loadFile(folder)
	var note string
	if errors.Is(err, errDamaged) {
		note, err = err.Error(), nil
	}
	if err != nil {
		return err
	}
	if st != nil && at > now+24*60*60 {
		if d.aheadSince == 0 {
			d.aheadSince = up
		}
		if up-d.aheadSince < aheadGrace {
			return errors.New("waiting: the saved history is dated more than a day ahead of the server's clock. It is set aside if the clock still says so in 15 minutes")
		}
		if err := setAside(folder, ".future"); err != nil {
			return err
		}
		note = fmt.Sprintf("The saved history was dated more than a day ahead of the server's clock. It was set aside as %s/%s.future and a new one was started.", folder, fileName)
		st, at = nil, 0
	}
	d.aheadSince = 0
	d.mu.Lock()
	held := d.history.Past
	d.mu.Unlock()
	past := held
	// The history already held, ex. from another folder, is kept with the file's.
	if st != nil {
		past = combine(held, st)
	}
	d.file = days(st)
	d.mu.Lock()
	defer d.mu.Unlock()
	if note != "" {
		log.Print(note)
	}
	d.loadNote, d.history.Past, d.pastAt, d.loadedFrom = note, past, at, folder
	return nil
}

// keep loads and saves. It is called after every round of readings; force saves
// now whatever the interval and the disks say (the Save button, an update, a stop).
func (d *daemon) keep(force bool) {
	d.saving.Lock()
	defer d.saving.Unlock()
	d.keepLocked(force)
}

// timed is the save after a round of readings. It runs beside the reading, and
// not at all while an earlier one has not come back.
func (d *daemon) timed() {
	if !d.saving.TryLock() {
		return
	}
	defer d.saving.Unlock()
	d.keepLocked(false)
}

// working notes that the folder is being worked on, so that a call that never
// comes back is seen. The result ends the note.
func (d *daemon) working() func() {
	now, _, _, _ := clocks()
	d.mu.Lock()
	d.busySince = now
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		d.busySince = 0
		d.mu.Unlock()
	}
}

// stuck is since when a save has not come back, or 0.
func (d *daemon) stuck() int64 {
	now, _, _, _ := clocks()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.busySince != 0 && now-d.busySince >= 60 {
		return d.busySince
	}
	return 0
}

func (d *daemon) keepLocked(force bool) {
	s := d.readSettings()
	if s.Folder != d.waitFor {
		d.waitFor, d.waitSince, d.file, d.aheadSince = s.Folder, 0, nil, 0
	}
	if s.Folder == "" {
		d.say("", 0)
		return
	}
	now, _, _, up := clocks()
	if !force {
		d.use.observe(up)
	}
	d.mu.Lock()
	loaded, pastAt := d.loadedFrom == s.Folder, d.pastAt
	d.mu.Unlock()
	due := up-d.lastTry >= float64(s.Interval*60)
	if loaded && !force && !due {
		return
	}
	if now < clockFloor {
		d.say("waiting: the server's clock is not set", 0)
		return
	}
	defer d.working()()
	// Right after a save, ex. the one at a stop or an update, the disks are awake:
	// the sampler that follows reads the history without asking them.
	var overdue bool
	if loaded || force || !justSaved(s.Folder, up) {
		var latest int64
		var err error
		overdue, latest, err = d.mayTouch(s, up, force)
		if err != nil {
			d.say(err.Error(), latest)
			return
		}
	}
	d.waitSince = 0
	if !loaded {
		err := d.load(s.Folder, now, up)
		d.touched()
		if err != nil {
			d.say(err.Error(), 0)
			return
		}
		d.lastTry = up
		// After a whole day of waiting the save is not put off once more.
		if !force && !overdue {
			d.say("", 0)
			return
		}
		d.mu.Lock()
		pastAt = d.pastAt
		d.mu.Unlock()
	}
	now, _, shift, _ := clocks()
	// A clock behind the saved file would drop what is in it as "from the future".
	if now < pastAt-60 {
		d.say("waiting: the server's clock is behind the saved history", 0)
		return
	}
	d.mu.Lock()
	all := d.history.merged(now, shift)
	d.mu.Unlock()
	d.lastTry = up
	if len(all.Series) == 0 {
		d.say("", 0)
		return
	}
	keepOld := mostExpires(d.file, all.Head[len(levels)-1])
	err := saveFile(s.Folder, all, now, keepOld)
	d.touched()
	if err != nil {
		d.say(err.Error(), 0)
		return
	}
	d.file = days(all)
	noteSave(s.Folder)
	d.mu.Lock()
	defer d.mu.Unlock()
	if keepOld {
		d.loadNote = fmt.Sprintf("Most of the saved history was more than 30 days old by the server's clock. The file as it was is kept as %s/%s.old.", s.Folder, fileName)
		log.Print(d.loadNote)
	}
	// Another folder may have been chosen while this save was on its way.
	if d.settings.Folder != s.Folder {
		return
	}
	d.savedAt, d.saveState, d.latest = now, "", 0
}

// noteSave leaves word, in memory, of when and where the last save went.
func noteSave(folder string) {
	_, _, _, up := clocks()
	if err := os.WriteFile(savedFile(), fmt.Appendf(nil, "%.0f %s", up, folder), 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Print(err)
	}
}

// justSaved says whether this folder, on a pool that is still mounted, was
// saved to so shortly ago that its disks cannot have gone to sleep.
func justSaved(folder string, up float64) bool {
	b, err := os.ReadFile(savedFile())
	if err != nil {
		return false
	}
	when, where, _ := strings.Cut(string(b), " ")
	at, err := strconv.ParseFloat(when, 64)
	if err != nil || where != folder || up-at < -1 || up-at >= settle {
		return false
	}
	list, err := mounts()
	if err != nil {
		return false
	}
	_, err = mountOf(folder, list)
	return err == nil
}

// touched notes that this program has just used the disk, so that its own use
// is not taken for a reason to use it again.
func (d *daemon) touched() {
	_, _, _, up := clocks()
	d.use.ours(up)
}

// last saves, without holding the caller up for longer than wait.
func (d *daemon) last(wait time.Duration) {
	done := make(chan struct{})
	go func() {
		d.keep(true)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
		log.Printf("not saved: the folder did not answer within %s", wait)
	}
}

// round reads every source once and lets a due save start.
func (d *daemon) round(wait time.Duration) {
	d.tick(wait)
	go d.timed()
}

// logFull is the size at which the log, which is in memory, starts again.
const logFull = 64 << 10

type shortLog struct{ f *os.File }

func (l shortLog) Write(p []byte) (int, error) {
	if info, err := l.f.Stat(); err == nil && info.Mode().IsRegular() && info.Size() > logFull {
		if err := l.f.Truncate(0); err != nil {
			return 0, err
		}
	}
	return l.f.Write(p)
}

type request struct {
	Op     string   `json:"op"`
	IDs    []string `json:"ids,omitempty"`
	Period string   `json:"range,omitempty"`
}

type status struct {
	Series   []Listed `json:"series"`
	Settings Settings `json:"settings"`
	Saved    int64    `json:"saved"`    // last save by this run
	Loaded   int64    `json:"loaded"`   // time of the file that was read
	Saving   string   `json:"saving"`   // why it is not being saved
	Latest   int64    `json:"latest"`   // when it is saved at the latest, if waiting
	Note     string   `json:"note"`     // a damaged file or unusable settings
	Problems []string `json:"problems"` // sources that give nothing
	Now      int64    `json:"now"`
}

func (d *daemon) status() status {
	now, _, shift, _ := clocks()
	d.mu.Lock()
	defer d.mu.Unlock()
	series := d.history.metas(shift)
	for i := range series {
		series[i].Meta = series[i].shown()
	}
	out := status{Series: series, Settings: d.settings, Saved: d.savedAt, Loaded: d.pastAt,
		Saving: d.saveState, Latest: d.latest, Now: now, Problems: []string{}}
	if d.busySince != 0 && now-d.busySince >= 60 {
		out.Saving, out.Latest = "a save has not come back since "+time.Unix(d.busySince, 0).Format("2 Jan 15:04"), 0
	}
	out.Note = strings.TrimSpace(d.settingsErr + " " + d.loadNote)
	for name, said := range d.problem {
		if said != "" {
			out.Problems = append(out.Problems, name+": "+said)
		}
	}
	slices.Sort(out.Problems)
	return out
}

func (d *daemon) answer(r request) (any, error) {
	switch r.Op {
	case "list":
		d.readSettings()
		return d.status(), nil
	case "data":
		now, _, shift, _ := clocks()
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.history.curves(r.IDs, r.Period, now, shift)
	case "save":
		// The answer does not wait for a folder that does not answer.
		if d.stuck() == 0 {
			d.last(40 * time.Second)
		}
		return d.status(), nil
	}
	return nil, errors.New("unknown request")
}

type reply struct {
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

func (d *daemon) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(50 * time.Second))
	var r request
	var out reply
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		return
	}
	data, err := d.answer(r)
	if err == nil {
		out.Data, err = json.Marshal(data)
	}
	if err != nil {
		out.Error = err.Error()
	}
	if err := json.NewEncoder(c).Encode(out); err != nil {
		log.Printf("answering: %v", err)
	}
}

// lockRun holds a lock for as long as the process lives: one sampler at a time.
func lockRun() (*os.File, error) {
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(pidFile(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errRunning
	}
	return f, nil
}

var errRunning = errors.New("the sampler is already running")

func runDaemon() error {
	lock, err := lockRun()
	if err != nil {
		return err
	}
	defer lock.Close()
	log.SetOutput(shortLog{os.Stderr})
	if err := lock.Truncate(0); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(lock, "%d\n", os.Getpid()); err != nil {
		return err
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	// The program's own files are for root alone.
	syscall.Umask(0o077)
	if err := os.Remove(socketFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", socketFile())
	if err != nil {
		return err
	}
	defer os.Remove(socketFile())
	d := newDaemon()
	d.readSettings()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go d.serve(c)
		}
	}()
	step := float64(levels[0].Step)
	for {
		d.round(12 * time.Second)
		up, err := uptime()
		if err != nil {
			return err
		}
		// A second past the next step, so a late timer stays inside it.
		next := (float64(int64(up/step))+1)*step + 1 - up
		select {
		case <-stop:
			l.Close()
			d.last(30 * time.Second)
			return nil
		case <-time.After(time.Duration(next * float64(time.Second))):
		}
	}
}
