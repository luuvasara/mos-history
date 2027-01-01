package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// world is a made-up server under a temporary folder.
func world(t *testing.T) string {
	t.Helper()
	w, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := []string{procDir, sysDir, devDir, bootDir, mntDir, branchDir, runDir, externalFile}
	procDir, sysDir, devDir, bootDir = w+"/proc", w+"/sys", w+"/dev", w+"/boot"
	mntDir, branchDir, runDir, externalFile = w+"/mnt", w+"/mergerfs", w+"/run", w+"/external.json"
	t.Cleanup(func() {
		procDir, sysDir, devDir, bootDir, mntDir, branchDir, runDir, externalFile = old[0], old[1], old[2], old[3], old[4], old[5], old[6], old[7]
	})
	for _, d := range []string{procDir, sysDir + "/class/block", devDir, bootDir + "/optional/plugins/history", mntDir, w + "/bin"} {
		must(t, os.MkdirAll(d, 0o755))
	}
	t.Setenv("PATH", w+"/bin:/usr/bin:/bin")
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, path, text string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(text), 0o644))
}

// standIn is a program that notes how it was called and prints a text.
func standIn(t *testing.T, w, name, out string) {
	t.Helper()
	must(t, os.WriteFile(w+"/bin/"+name, []byte("#!/bin/sh\necho \"$*\" >>'"+w+"/"+name+".calls'\ncat <<'END'\n"+out+"\nEND\n"), 0o755))
}

func calls(w, name string) string {
	b, _ := os.ReadFile(w + "/" + name + ".calls")
	return string(b)
}

var cpuMeta = Meta{ID: "cpu", Group: "processor", Name: "Processor use", Unit: "%"}

func curve(t *testing.T, h History, period string, now, shift int64) Curve {
	t.Helper()
	a, err := h.curves([]string{"cpu"}, period, now, shift)
	must(t, err)
	if len(a.Series) != 1 {
		t.Fatalf("series: %d", len(a.Series))
	}
	return a.Series[0]
}

func values(c Curve) (out []float32) {
	for _, v := range c.Avg {
		if v != nil {
			out = append(out, *v)
		}
	}
	return out
}

func TestStepsKeepLowestMeanHighest(t *testing.T) {
	h := History{Live: newStore()}
	const t0 = 7200
	for i, v := range []float64{10, 20, 60, 30} { // two 15 s points, one 120 s point
		h.Live.Add(cpuMeta, v, t0+int64(i)*10)
	}
	c := curve(t, h, "24h", t0+40, 0)
	last := len(c.Avg) - 1
	if *c.Min[last] != 10 || *c.Avg[last] != 30 || *c.Max[last] != 60 {
		t.Fatalf("120 s point: %v %v %v", *c.Min[last], *c.Avg[last], *c.Max[last])
	}
	if got := values(curve(t, h, "1h", t0+40, 0)); !slices.Equal(got, []float32{15, 60, 30}) {
		t.Fatalf("15 s points: %v", got)
	}
	if *c.Lowest != 10 || *c.Highest != 60 {
		t.Fatalf("lowest and highest keep short peaks: %v %v", *c.Lowest, *c.Highest)
	}
}

func TestGapsStayGaps(t *testing.T) {
	h := History{Live: newStore()}
	h.Live.Add(cpuMeta, 5, 3600)
	h.Live.Add(cpuMeta, 7, 3600+300)
	c := curve(t, h, "1h", 3600+300, 0)
	n := len(c.Avg)
	for i := n - 20; i < n-1; i++ {
		if c.Avg[i] != nil {
			t.Fatalf("point %d is %v, not a gap", i, *c.Avg[i])
		}
	}
	if *c.Avg[n-21] != 5 || *c.Avg[n-1] != 7 {
		t.Fatal("the readings moved")
	}
	// Long after, nothing is "now" and nothing wraps around into the window.
	later := curve(t, h, "1h", 3600+86400, 0)
	if later.Now != nil || len(values(later)) != 0 {
		t.Fatalf("old readings came back: %v %v", later.Now, values(later))
	}
}

func TestRingWrapsAndStaysFixed(t *testing.T) {
	h := History{Live: newStore()}
	for i := range int64(3000) {
		h.Live.Add(cpuMeta, float64(i), i*15)
	}
	got := values(curve(t, h, "1h", 2999*15, 0))
	if len(got) != 240 || got[0] != 2760 || got[239] != 2999 {
		t.Fatalf("%d points from %v to %v", len(got), got[0], got[len(got)-1])
	}
	var size int64
	for _, l := range levels {
		size += l.Slots
	}
	if size != slotsPerSeries || len(h.Live.Series["cpu"].Rings[0].Avg) != 240 {
		t.Fatal("ring sizes")
	}
}

func TestClockJumpMovesThisRunAndKeepsThePast(t *testing.T) {
	past := newStore()
	const wall = 1_800_000_000
	past.Add(cpuMeta, 11, wall-7200)
	h := History{Live: newStore(), Past: past}
	h.Live.Add(cpuMeta, 22, 100) // 100 s after the start
	// The clock is wrong at first (1000 s after 1970), then set from the network.
	if c := curve(t, h, "24h", 1100, 1000); !slices.Equal(values(c), []float32{22}) {
		t.Fatalf("before: %v", values(c))
	}
	c := curve(t, h, "24h", wall+100, wall)
	if got := values(c); !slices.Equal(got, []float32{11, 22}) {
		t.Fatalf("after the clock was set: %v", got)
	}
}

func TestRenamedAndRemovedSensorKeepsNameAndHistory(t *testing.T) {
	h := History{Live: newStore()}
	m := Meta{ID: "sensor.a", Group: "temperature", Name: "CPU", Unit: "°C", Mapped: true}
	h.Live.Add(m, 40, 100)
	m.Name = "Processor"
	h.Live.Add(m, 41, 200)
	h.Live.Add(Meta{ID: "sensor.a", Group: "temperature", Name: "coretemp Core 0", Unit: "°C"}, 42, 300)
	l := h.metas(0)
	if len(l) != 1 || l[0].Name != "Processor" || l[0].Seen != 300 {
		t.Fatalf("%+v", l)
	}
	a, err := h.curves([]string{"sensor.a"}, "24h", 3000, 0)
	must(t, err)
	if len(values(a.Series[0])) != 3 || a.Series[0].Now != nil {
		t.Fatalf("history of a sensor that is gone: %v", values(a.Series[0]))
	}
}

func TestTooManySeries(t *testing.T) {
	st := newStore()
	for i := range maxSeries + 5 {
		st.Add(Meta{ID: strconv.Itoa(i)}, 1, 10)
	}
	if len(st.Series) != maxSeries {
		t.Fatal(len(st.Series))
	}
	st.Add(Meta{ID: "late"}, 1, 10+7200)
	if st.Series["late"] == nil || len(st.Series) != maxSeries {
		t.Fatal("a silent series did not make room")
	}
}

func TestBadNumbersAreLeftOut(t *testing.T) {
	st := newStore()
	st.Add(cpuMeta, math.NaN(), 10)
	st.Add(cpuMeta, math.Inf(1), 10)
	st.Add(cpuMeta, 1e300, 10)
	if len(st.Series) != 0 {
		t.Fatal("kept")
	}
}

const now = 1_800_000_000

func filled() (History, int64) {
	h := History{Live: newStore()}
	high := 80.0
	h.Live.Add(Meta{ID: "cpu", Name: "Processor use", Unit: "%", High: &high}, 33, 1000)
	return h, now - 1000
}

func TestSaveAndLoad(t *testing.T) {
	w := world(t)
	dir := w + "/mnt/pool/history"
	must(t, os.MkdirAll(w+"/mnt/pool", 0o755))
	h, shift := filled()
	must(t, saveFile(dir, h.merged(now, shift), now, false))
	st, at, err := loadFile(dir)
	must(t, err)
	if at != now || *st.Series["cpu"].Meta.High != 80 {
		t.Fatal(at, st.Series["cpu"].Meta)
	}
	got := values(curve(t, History{Live: newStore(), Past: st}, "24h", now+60, 0))
	if !slices.Equal(got, []float32{33}) {
		t.Fatal(got)
	}
	info, err := os.Stat(dir + "/" + fileName)
	must(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
}

func TestDamagedFileIsSetAside(t *testing.T) {
	w := world(t)
	dir := w + "/mnt/pool/history"
	h, shift := filled()
	must(t, saveFile(dir, h.merged(now, shift), now, false))
	good, err := os.ReadFile(dir + "/" + fileName)
	must(t, err)
	flipped := bytes.Clone(good)
	flipped[len(flipped)/2] ^= 0xff
	for name, bad := range map[string][]byte{"nothing": {}, "text": []byte("no"), "cut": good[:len(good)/2], "flipped": flipped} {
		must(t, os.WriteFile(dir+"/"+fileName, bad, 0o600))
		st, _, err := loadFile(dir)
		if st != nil || !errors.Is(err, errDamaged) {
			t.Fatalf("%s: %v", name, err)
		}
		kept, err := os.ReadFile(dir + "/" + fileName + ".damaged")
		must(t, err)
		if !bytes.Equal(kept, bad) {
			t.Fatal("not set aside")
		}
		if _, err := os.Stat(dir + "/" + fileName); err == nil {
			t.Fatal("still there")
		}
	}
	// A file of the right form with a ring of the wrong size is refused too.
	short := h.merged(now, shift)
	short.Series["cpu"].Rings[1].Avg = []float32{1}
	var b bytes.Buffer
	must(t, encode(&b, short, now))
	if _, _, err := decode(&b); !errors.Is(err, errDamaged) {
		t.Fatal(err)
	}
}

type full struct{}

func (full) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestFullDiskKeepsTheOldFile(t *testing.T) {
	w := world(t)
	dir := w + "/mnt/pool/history"
	h, shift := filled()
	must(t, saveFile(dir, h.merged(now, shift), now, false))
	before, err := os.ReadFile(dir + "/" + fileName)
	must(t, err)
	limit = func(io.Writer) io.Writer { return full{} }
	t.Cleanup(func() { limit = func(x io.Writer) io.Writer { return x } })
	err = saveFile(dir, h.merged(now, shift), now, false)
	if err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatal(err)
	}
	after, err := os.ReadFile(dir + "/" + fileName)
	must(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("the saved file changed")
	}
	if _, err := os.Stat(dir + "/" + fileName + ".tmp"); err == nil {
		t.Fatal("the half written file is left")
	}
}

func TestLinksAreNotFollowed(t *testing.T) {
	w := world(t)
	must(t, os.MkdirAll(w+"/mnt/pool/elsewhere", 0o755))
	must(t, os.Symlink(w+"/mnt/pool/elsewhere", w+"/mnt/pool/history"))
	h, shift := filled()
	if err := saveFile(w+"/mnt/pool/history", h.merged(now, shift), now, false); err == nil {
		t.Fatal("a link as the folder was followed")
	}
	put(t, w+"/secret", "x")
	must(t, os.MkdirAll(w+"/mnt/pool/h2", 0o700))
	must(t, os.Symlink(w+"/secret", w+"/mnt/pool/h2/"+fileName))
	if _, _, err := loadFile(w + "/mnt/pool/h2"); err == nil {
		t.Fatal("a link as the file was followed")
	}
}

func TestFolderAndSettings(t *testing.T) {
	w := world(t)
	for _, bad := range []string{"/boot/x", w + "/mnt/pool", w + "/mnt/pool/../x", w + "/mnt/pool/a;b", "relative/x", "/mnt2/a/b"} {
		if checkFolder(bad) == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	must(t, checkFolder(w+"/mnt/pool/My history"))
	s, err := loadSettings()
	must(t, err)
	if s.Folder != "" || s.Interval != 60 {
		t.Fatal("default is memory only", s)
	}
	put(t, settingsFile(), "{nonsense")
	s, err = loadSettings()
	if err == nil || s.Folder != "" {
		t.Fatal("damaged settings", s, err)
	}
	s = Settings{Folder: w + "/mnt/pool/h", Interval: 1}
	if saveSettings(s) == nil {
		t.Fatal("an interval of a minute was taken")
	}
	s.Interval = 30
	must(t, saveSettings(s))
	first, err := os.Stat(settingsFile())
	must(t, err)
	must(t, saveSettings(Settings{Folder: s.Folder, Interval: 30, Card: []string{}}))
	second, err := os.Stat(settingsFile())
	must(t, err)
	if !os.SameFile(first, second) {
		t.Fatal("the stick was written without a change")
	}
}

// disk adds a disk to the made-up /sys.
func disk(t *testing.T, name string, rotational bool) {
	t.Helper()
	r := "0"
	if rotational {
		r = "1"
	}
	put(t, sysfs("class", "block", name, "queue", "rotational"), r+"\n")
	put(t, sysfs("class", "block", name, "removable"), "0\n")
	put(t, devDir+"/"+name, "")
}

func TestSleepingDiskIsNotWritten(t *testing.T) {
	w := world(t)
	disk(t, "sda", true)
	disk(t, "sdb", true)
	disk(t, "sdc", false)
	put(t, procDir+"/mounts", devDir+"/sda "+w+"/mnt/slow xfs rw 0 0\n"+devDir+"/sdc "+w+"/mnt/fast xfs rw 0 0\n")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	standIn(t, w, "hdparm", "/dev/x:\n drive state is:  standby")
	d := newDaemon()
	d.history.Live.Add(cpuMeta, 1, 990)
	save := func(folder string, anyway bool) bool {
		must(t, saveSettings(Settings{Folder: folder, Interval: 60, Card: []string{}, Anyway: anyway}))
		// The first round reads the saved history, the next one saves.
		for range 2 {
			d.lastTry = -1e9
			d.keep(false)
		}
		_, err := os.Stat(folder + "/" + fileName)
		return err == nil
	}
	if save(w+"/mnt/slow/h", false) {
		t.Fatal("written to a sleeping disk")
	}
	if _, err := os.Stat(w + "/mnt/slow/h"); err == nil || !strings.Contains(d.saveState, "asleep") {
		t.Fatalf("touched, or no reason: %q", d.saveState)
	}
	if !strings.Contains(calls(w, "hdparm"), "-C "+devDir+"/sda") || strings.Contains(calls(w, "hdparm"), "sdb") {
		t.Fatalf("asked: %q", calls(w, "hdparm"))
	}
	// Flash has no state to ask.
	if !save(w+"/mnt/fast/h", false) {
		t.Fatal("not written to flash: " + d.saveState)
	}
	// Controls: awake, or told to write anyway.
	standIn(t, w, "hdparm", "drive state is:  active/idle")
	if !save(w+"/mnt/slow/h", false) {
		t.Fatal("not written to an awake disk: " + d.saveState)
	}
	standIn(t, w, "hdparm", "drive state is:  standby")
	if !save(w+"/mnt/slow/h2", true) {
		t.Fatal("not written although told to: " + d.saveState)
	}
}

func TestMergedPoolAsksEveryBranch(t *testing.T) {
	w := world(t)
	disk(t, "sda", true)
	disk(t, "sdb", true)
	list := []mount{{"pool", w + "/mnt/data", "fuse.mergerfs"},
		{devDir + "/sda", w + "/mergerfs/data/disk1", "xfs"}, {devDir + "/sdb", w + "/mergerfs/data/disk2", "xfs"}}
	got, err := disksOf(list[0], list, 0)
	must(t, err)
	if !slices.Equal(got, []string{"sda", "sdb"}) {
		t.Fatal(got)
	}
	// Under a NonRAID device the disks are not told: every hard disk must then be awake.
	put(t, sysfs("class", "block", "nmd1p1", "dev"), "9:1")
	put(t, procDir+"/mounts", devDir+"/nmd1p1 "+w+"/mnt/array xfs rw 0 0\n")
	standIn(t, w, "hdparm", "drive state is:  standby")
	if err := allAwake(w+"/mnt/array/h", nil); err == nil || !strings.Contains(err.Error(), "sda") {
		t.Fatal(err)
	}
}

func TestPoolNotMounted(t *testing.T) {
	w := world(t)
	put(t, procDir+"/mounts", "auto "+w+"/mnt/gone autofs rw 0 0\n")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	d := newDaemon()
	d.history.Live.Add(cpuMeta, 1, 990)
	must(t, saveSettings(Settings{Folder: w + "/mnt/gone/h", Interval: 60, Card: []string{}, Anyway: true}))
	d.keep(true)
	if _, err := os.Stat(w + "/mnt/gone"); err == nil {
		t.Fatal("a folder was made where no pool is mounted")
	}
	if !strings.Contains(d.saveState, "no pool is mounted") {
		t.Fatal(d.saveState)
	}
}

func TestClockBehindTheFileIsNotSaved(t *testing.T) {
	w := world(t)
	put(t, procDir+"/mounts", "tmpfs "+w+"/mnt/pool tmpfs rw 0 0\n")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	must(t, os.MkdirAll(w+"/mnt/pool", 0o755))
	h, shift := filled()
	ahead := time.Now().Unix() + 3600
	must(t, saveFile(w+"/mnt/pool/h", h.merged(now, shift), ahead, false))
	must(t, saveSettings(Settings{Folder: w + "/mnt/pool/h", Interval: 60, Card: []string{}}))
	d := newDaemon()
	d.history.Live.Add(cpuMeta, 1, 990)
	d.keep(true)
	_, at, err := loadFile(w + "/mnt/pool/h")
	must(t, err)
	if at != ahead || !strings.Contains(d.saveState, "clock is behind") {
		t.Fatal(at, d.saveState)
	}
}

func hwmon(t *testing.T, w, n, name, device string) {
	t.Helper()
	put(t, sysfs("class", "hwmon", n, "name"), name+"\n")
	if device != "" {
		must(t, os.MkdirAll(w+"/devices/"+device, 0o755))
		must(t, os.Symlink(w+"/devices/"+device, sysfs("class", "hwmon", n, "device")))
	}
}

const sensorsOut = `{"coretemp-isa-0000":{"Adapter":"ISA adapter","Package id 0":{"temp1_input":45.000,"temp1_max":80.000,"temp1_crit":100.000},"Odd":{"temp2_input":65261.850,"temp2_max":65261.850}}}
{}
{"nct6775-isa-0290":{"fan1":{"fan1_input":900.000,"fan1_min":300.000},"in0":{"in0_input":1.000,"in0_min":0.000,"in0_max":1.700},"+12V":{"in1_input":1.000,"in1_min":0.900,"in1_max":1.100}}}`

func TestDiskSensorsAreNeverAsked(t *testing.T) {
	w := world(t)
	hwmon(t, w, "hwmon0", "coretemp", "platform/coretemp.0")
	hwmon(t, w, "hwmon1", "drivetemp", "pci/host0/target0:0:0/0:0:0:0")
	hwmon(t, w, "hwmon2", "otherdisk", "pci/host1/target1:0:0/1:0:0:0")
	hwmon(t, w, "hwmon3", "nct6775", "platform/nct6775.656")
	hwmon(t, w, "hwmon4", "nvme", "pci0000:00/0000:01:00.0/nvme/nvme0")
	standIn(t, w, "sensors", sensorsOut)
	both, err := newSampler().sensors()
	must(t, err)
	got := byID(both)
	if got["sensor.coretemp-isa-0000.Package id 0.temp1_input"].v != 45 || got["sensor.nct6775-isa-0290.fan1.fan1_input"].v != 900 {
		t.Fatalf("a chip is missing: %+v", both)
	}
	for _, bad := range []string{"", "{} {", "{} x"} {
		if _, err := sensorReadings([]byte(bad), nil); err == nil {
			t.Fatalf("%q was taken as an answer", bad)
		}
	}
	if got := calls(w, "sensors"); got != "-j coretemp-* nct6775-*\n" {
		t.Fatalf("sensors was called with %q", got)
	}
	// With only disk sensors, sensors is not called at all: without names it reads every chip.
	must(t, os.RemoveAll(sysfs("class", "hwmon", "hwmon0")))
	must(t, os.RemoveAll(sysfs("class", "hwmon", "hwmon3")))
	must(t, os.Remove(w+"/sensors.calls"))
	list, err := newSampler().sensors()
	must(t, err)
	if calls(w, "sensors") != "" || len(list) != 0 {
		t.Fatalf("called with %q", calls(w, "sensors"))
	}
}

func byID(list []reading) map[string]reading {
	out := map[string]reading{}
	for _, r := range list {
		out[r.ID] = r
	}
	return out
}

func TestSensorNamesScalesAndMarks(t *testing.T) {
	world(t)
	put(t, sensorsFile(), `{"temperature":[{"name":"Processor","source":"coretemp-isa-0000.Package id 0.temp1_input","unit":"°C","enabled":true}],
	"voltage":[{"name":"12 V rail","source":"nct6775-isa-0290.+12V.in1_input","unit":"V","enabled":true,"multiplier":12}],
	"fan":[{"name":"Front","source":"nct6775-isa-0290.fan1.fan1_input","unit":"RPM","enabled":true},
	{"name":"Front duty","source":"nct6775-isa-0290.fan1.fan1_input","unit":"%","enabled":true,"transform":"percentage","value_range":{"min":0,"max":1800}}],
	"other":[{"name":"off","source":"nct6775-isa-0290.in0.in0_input","enabled":false}]}`)
	set, err := mosSensors()
	must(t, err)
	list, err := sensorReadings([]byte(sensorsOut), set)
	must(t, err)
	// What the page shows: MOS's conversion on the reading and its marks.
	for i, r := range list {
		list[i].Meta, list[i].v = r.shown(), r.convert(r.v)
	}
	got := byID(list)
	p := got["sensor.coretemp-isa-0000.Package id 0.temp1_input"]
	if p.Name != "Processor" || p.v != 45 || *p.High != 80 || *p.Crit != 100 {
		t.Fatalf("%+v", p)
	}
	v := got["sensor.nct6775-isa-0290.+12V.in1_input"]
	if v.v != 12 || *v.Low != 10.8 || *v.High != 13.2 {
		t.Fatalf("%+v %v %v", v, *v.Low, *v.High)
	}
	if got["sensor.nct6775-isa-0290.fan1.fan1_input.percent"].v != 50 || *got["sensor.nct6775-isa-0290.fan1.fan1_input"].Low != 300 {
		t.Fatal("fan")
	}
	if _, ok := got["sensor.nct6775-isa-0290.in0.in0_input"]; ok {
		t.Fatal("a sensor switched off in MOS is recorded")
	}
	if _, ok := got["sensor.coretemp-isa-0000.Odd.temp2_input"]; ok {
		t.Fatal("65261 degrees")
	}
}

func TestUPS(t *testing.T) {
	w := world(t)
	standIn(t, w, "upsc", "battery.charge: 97\nbattery.charge.low: 10\nbattery.runtime: 1200\ninput.voltage: 231.0\ninput.transfer.low: 180\ninput.transfer.high: 260\nups.load: 23\nups.status: OL")
	s := newSampler()
	list, err := s.ups()
	if err != nil || len(list) != 0 || calls(w, "upsc") != "" {
		t.Fatal("asked without MOS being set to use a UPS", err)
	}
	put(t, nutFile(), `{"enabled":true,"mode":"netclient","monitor":{"upsname":"ups","host":"192.0.2.1","port":3493}}`)
	list, err = s.ups()
	must(t, err)
	got := byID(list)
	if calls(w, "upsc") != "ups@192.0.2.1:3493\n" || got["ups.load"].v != 23 || *got["ups.charge"].Low != 10 || got["ups.runtime"].v != 1200 || *got["ups.input"].High != 260 {
		t.Fatal(list, calls(w, "upsc"))
	}
	put(t, nutFile(), `{"enabled":true,"mode":"netclient","monitor":{"upsname":"-h","host":"a b"}}`)
	if _, err := s.ups(); err == nil {
		t.Fatal("a name that is an option was passed on")
	}
}

func TestProcessorMemoryNetworkPools(t *testing.T) {
	w := world(t)
	s := newSampler()
	put(t, procDir+"/stat", "cpu 100 0 100 800 0 0 0 0 0 0\n")
	list, err := s.cpu()
	must(t, err)
	if len(list) != 0 {
		t.Fatal("a rate from one look", list)
	}
	put(t, procDir+"/stat", "cpu 150 0 150 900 0 0 0 0 0 0\n")
	list, err = s.cpu()
	must(t, err)
	if list[0].v != 50 {
		t.Fatal(list)
	}
	put(t, procDir+"/meminfo", "MemTotal: 1000 kB\nMemAvailable: 400 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	list, err = s.memory()
	must(t, err)
	if len(list) != 1 || list[0].v != 600*1024 {
		t.Fatal(list)
	}
	must(t, os.MkdirAll(sysfs("class", "net", "eth0", "device"), 0o755))
	must(t, os.MkdirAll(sysfs("class", "net", "docker0"), 0o755))
	count := func(n string) {
		put(t, sysfs("class", "net", "eth0", "statistics", "rx_bytes"), n+"\n")
		put(t, sysfs("class", "net", "docker0", "statistics", "rx_bytes"), n+"\n")
	}
	count("1000")
	_, err = s.network(10)
	must(t, err)
	count("31000")
	list, err = s.network(25)
	must(t, err)
	if len(list) != 1 || list[0].ID != "net.eth0.rx" || list[0].v != 2000 {
		t.Fatal(list)
	}
	count("10") // reset
	list, err = s.network(40)
	must(t, err)
	if len(list) != 0 {
		t.Fatal("a rate from a reset counter", list)
	}
	must(t, os.MkdirAll(w+"/mnt/tank", 0o755))
	put(t, poolsFile(), `[{"name":"tank","type":"zfs","config":{"usage_alert":{"warning":80}}},{"name":"away","type":"xfs"},{"name":"-x"}]`)
	put(t, procDir+"/mounts", "tank "+w+"/mnt/tank zfs rw 0 0\n")
	standIn(t, w, "zfs", "250\t750")
	list, err = s.pools()
	must(t, err)
	if len(list) != 1 || list[0].v != 250 || list[0].Total != 1000 || *list[0].High != 800 {
		t.Fatal(list)
	}
}

func TestArguments(t *testing.T) {
	world(t)
	var out bytes.Buffer
	bad := func(j string) []string { return []string{"save", base64.RawURLEncoding.EncodeToString([]byte(j))} }
	for _, args := range [][]string{{}, {"nothing"}, {"data"}, {"data", "!!"}, bad(`{"interval":null}`), bad(`{"interval":"soon"}`), bad(`{"folder":""}`), {"save", base64.RawURLEncoding.EncodeToString([]byte(`{"folder":"/etc/x"}`))}} {
		if run(args, &out) == nil {
			t.Errorf("%v was taken", args)
		}
	}
	h := History{Live: newStore()}
	if _, err := h.curves(nil, "2h", 1, 0); err == nil {
		t.Error("period")
	}
	if _, err := h.curves(make([]string, 9), "1h", 1, 0); err == nil {
		t.Error("too many")
	}
	b, err := json.Marshal(Answer{Series: []Curve{{Avg: []*float32{nil}}}})
	must(t, err)
	if !strings.Contains(string(b), `"avg":[null]`) {
		t.Error(string(b))
	}
}

// sleeper is a made-up server with one hard disk whose state hdparm cannot tell.
type sleeper struct {
	t      *testing.T
	w      string
	d      *daemon
	folder string
}

func newSleeper(t *testing.T, hdparm string) sleeper {
	t.Helper()
	w := world(t)
	disk(t, "sda", true)
	put(t, procDir+"/mounts", devDir+"/sda "+w+"/mnt/slow xfs rw 0 0\n")
	standIn(t, w, "hdparm", hdparm)
	folder := w + "/mnt/slow/h"
	must(t, saveSettings(Settings{Folder: folder, Interval: 5, Card: []string{}}))
	d := newDaemon()
	d.history.Live.Add(cpuMeta, 1, 990)
	return sleeper{t, w, d, folder}
}

// at is one timed round at an uptime, with the disk's counter of reads and writes.
func (s sleeper) at(up, count int) {
	s.t.Helper()
	put(s.t, procDir+"/uptime", strconv.Itoa(up)+".00 1.0\n")
	put(s.t, procDir+"/diskstats", "   8       0 sda "+strconv.Itoa(count)+" 0 80 0 7 0 56 0 0 0 0\n")
	s.d.keep(false)
}

// took says whether a file was saved, and takes it away again.
func (s sleeper) took() bool {
	s.t.Helper()
	return os.Remove(s.folder+"/"+fileName) == nil
}

func TestDiskThatDoesNotTellIsSavedWhenInUse(t *testing.T) {
	s := newSleeper(t, "drive state is:  unknown")
	s.at(1000, 10)
	s.at(1015, 10)
	if s.took() || !strings.Contains(s.d.saveState, "sda does not tell") || s.d.status().Latest == 0 || s.d.loadedFrom != "" {
		t.Fatalf("unused disk touched, or no reason: %q", s.d.saveState)
	}
	s.at(1100, 12) // in use: the saved history is read
	if s.d.loadedFrom != s.folder || s.d.saveState != "" || s.d.status().Latest != 0 {
		t.Fatalf("not read from a disk in use: %q", s.d.saveState)
	}
	s.at(1410, 12)
	if s.took() {
		t.Fatal("saved to an unused disk")
	}
	s.at(1425, 13)
	if !s.took() {
		t.Fatal("not saved to a disk in use: " + s.d.saveState)
	}
	// Our own writing is no reason: the counter moves right after the save, then not.
	s.d.lastTry = -1e9
	for i, up := range []int{1440, 1455, 1514} {
		s.at(up, 20+i)
		if s.took() {
			t.Fatalf("our own save at 1425 was taken for use at %d", up)
		}
	}
	s.at(1530, 22)
	if s.took() {
		t.Fatal("saved without use")
	}
	// Use by somebody else, well after.
	s.at(1545, 23)
	if !s.took() {
		t.Fatal("not saved on later use: " + s.d.saveState)
	}
}

func TestANewSamplerDoesNotTakeTheLastOnesSaveForUse(t *testing.T) {
	s := newSleeper(t, "drive state is:  unknown")
	s.at(1000, 10)
	s.at(1015, 11)
	if s.d.loadedFrom != "" {
		t.Fatal("writes just after a start were taken for use")
	}
}

func TestDiskThatDoesNotTellIsSavedOnceADay(t *testing.T) {
	// hdparm that fails counts the same as one that says nothing.
	s := newSleeper(t, "")
	must(t, os.WriteFile(s.w+"/bin/hdparm", []byte("#!/bin/sh\nexit 1\n"), 0o755))
	s.at(1000, 10)
	s.at(1000+longestWait-15, 10)
	if s.took() {
		t.Fatal("saved before a day")
	}
	s.at(1000+longestWait, 10)
	if !s.took() {
		t.Fatal("not saved after a day: " + s.d.saveState)
	}
	// And the next wait is a whole day again.
	s.d.lastTry = -1e9
	s.at(1000+longestWait+600, 10)
	if s.took() || !strings.Contains(s.d.saveState, "does not tell") {
		t.Fatalf("saved again at once: %q", s.d.saveState)
	}
}

func TestSleepingDiskIsNeverForcedByTime(t *testing.T) {
	s := newSleeper(t, "drive state is:  standby")
	s.at(1000, 10)
	s.at(1000+2*longestWait, 10)
	if s.took() || !strings.Contains(s.d.saveState, "asleep") || s.d.status().Latest != 0 {
		t.Fatalf("a disk that says it sleeps: %q", s.d.saveState)
	}
}

func TestButtonAndStopSaveWhateverTheDiskSays(t *testing.T) {
	for _, state := range []string{"standby", "sleeping", "unknown"} {
		s := newSleeper(t, "drive state is:  "+state)
		put(t, procDir+"/uptime", "1000.00 1.0\n")
		s.d.keep(true)
		if !s.took() || s.d.saveState != "" {
			t.Fatalf("%s: the button did not save: %q", state, s.d.saveState)
		}
		s.d.last(time.Second)
		if !s.took() {
			t.Fatalf("%s: the stop did not save: %q", state, s.d.saveState)
		}
		if calls(s.w, "hdparm") != "" {
			t.Fatalf("%s: the disk was asked: %q", state, calls(s.w, "hdparm"))
		}
	}
}

func TestStopDoesNotHangOnADisk(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	release, entered := make(chan struct{}), make(chan struct{})
	var once sync.Once
	limit = func(w io.Writer) io.Writer { once.Do(func() { close(entered) }); <-release; return w }
	t.Cleanup(func() { limit = func(x io.Writer) io.Writer { return x } })
	s.d.last(200 * time.Millisecond)
	<-entered
	close(release)
	// Wait for the save that was left behind before the folder is removed.
	s.d.saving.Lock()
	s.d.saving.Unlock()
}

func TestSaveWhileSampling(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 2000 {
			s.d.mu.Lock()
			s.d.history.Live.Add(Meta{ID: "n" + strconv.Itoa(i%50)}, 1, int64(990+i))
			s.d.mu.Unlock()
		}
	}()
	for range 5 {
		s.d.keep(true)
	}
	wg.Wait()
	if _, _, err := loadFile(s.folder); err != nil {
		t.Fatal(err)
	}
}

func TestChangedConversionDoesNotMixValues(t *testing.T) {
	const id = "sensor.nct6775-isa-0290.fan1.fan1_input"
	raw := []byte(`{"nct6775-isa-0290":{"fan1":{"fan1_input":1200,"fan1_min":300}}}`)
	read := func(st *Store, settings string, at int64) {
		set := map[string][]mapping{}
		if settings != "" {
			put(t, sensorsFile(), settings)
			var err error
			set, err = mosSensors()
			must(t, err)
		}
		list, err := sensorReadings(raw, set)
		must(t, err)
		for _, r := range list {
			st.Add(r.Meta, r.v, at)
		}
	}
	world(t)
	const kilo = `{"fan":[{"name":"Front","source":"nct6775-isa-0290.fan1.fan1_input","unit":"kRPM","enabled":true,"divisor":1000}]}`
	check := func(h History, at, shift int64, unit string, want float32, low float64) {
		t.Helper()
		a, err := h.curves([]string{id}, "24h", at, shift)
		must(t, err)
		c := a.Series[0]
		if c.Unit != unit || c.Low == nil || *c.Low != low {
			t.Fatalf("unit %q, mark %v", c.Unit, c.Low)
		}
		for _, v := range values(c) {
			if v != want {
				t.Fatalf("mixed: %v, not all %v %s", values(c), want, unit)
			}
		}
	}
	h := History{Live: newStore()}
	read(h.Live, "", 100)
	read(h.Live, kilo, 300)
	check(h, 400, 0, "kRPM", 1.2, 0.3)
	// Taken out of MOS's settings: name, unit and conversion stay together.
	read(h.Live, "", 500)
	check(h, 600, 0, "kRPM", 1.2, 0.3)
	// The same over a restart: the file holds what was read.
	past := h.merged(now, now-600)
	after := History{Live: newStore(), Past: past}
	read(after.Live, "", 100)
	check(after, now+120, now, "kRPM", 1.2, 0.3)
	// Named again without a conversion: the whole graph is in RPM.
	read(after.Live, `{"fan":[{"name":"Front","source":"nct6775-isa-0290.fan1.fan1_input","unit":"RPM","enabled":true}]}`, 200)
	check(after, now+240, now, "RPM", 1200, 300)
}

func TestNowIsTheLastReading(t *testing.T) {
	h := History{Live: newStore()}
	h.Live.Add(cpuMeta, 0, 3600)
	h.Live.Add(cpuMeta, 80, 3615)
	for _, period := range []string{"1h", "24h", "7d", "30d"} {
		if c := curve(t, h, period, 3620, 0); c.Now == nil || *c.Now != 80 {
			t.Fatalf("%s: now is %v", period, c.Now)
		}
	}
}

func TestMoreSeriesThanTheFileHoldsKeepsTheCurrent(t *testing.T) {
	past := newStore()
	for i := range maxSeries {
		past.Add(Meta{ID: "a" + strconv.Itoa(i), Name: "a"}, 1, now-60)
	}
	h := History{Live: newStore(), Past: past}
	h.Live.Add(Meta{ID: "zz", Name: "zz"}, 2, 1000)
	all := h.merged(now, now-1000)
	if len(all.Series) != maxSeries || all.Series["zz"] == nil {
		t.Fatal("the series read now was left out")
	}
}

func TestLinkToAnotherPoolIsNotTouched(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	must(t, os.MkdirAll(s.w+"/mnt/other/history", 0o755))
	must(t, os.MkdirAll(s.w+"/mnt/slow", 0o755))
	must(t, os.Symlink(s.w+"/mnt/other/history", s.folder))
	for _, force := range []bool{false, false, true} {
		s.d.lastTry = -1e9
		s.d.keep(force)
	}
	left, err := os.ReadDir(s.w + "/mnt/other/history")
	must(t, err)
	if len(left) != 0 || !strings.Contains(s.d.saveState, "is a link") {
		t.Fatalf("followed: %v %q", left, s.d.saveState)
	}
}

func TestAutofsInsideAPoolIsNotTriggered(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	put(t, procDir+"/mounts", devDir+"/sda "+s.w+"/mnt/slow xfs rw 0 0\nauto "+s.folder+" autofs rw 0 0\n")
	s.d.keep(true)
	if _, err := os.Stat(s.folder); err == nil || !strings.Contains(s.d.saveState, "no pool is mounted") {
		t.Fatalf("touched: %q", s.d.saveState)
	}
}

func TestDamagedWarningGoesWithItsFolder(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	put(t, s.folder+"/"+fileName, "broken")
	s.d.keep(true)
	if !strings.Contains(s.d.status().Note, "damaged") {
		t.Fatal(s.d.status().Note)
	}
	must(t, saveSettings(Settings{Folder: s.w + "/mnt/slow/other", Interval: 5, Card: []string{}}))
	s.d.keep(true)
	if s.d.status().Note != "" {
		t.Fatal(s.d.status().Note)
	}
}

func TestExternalReadingsWithoutSensors(t *testing.T) {
	w := world(t)
	hwmon(t, w, "hwmon0", "coretemp", "platform/coretemp.0")
	must(t, os.WriteFile(w+"/bin/sensors", []byte("#!/bin/sh\nexit 1\n"), 0o755))
	put(t, sensorsFile(), `{"other":[{"name":"Room","source":"mos-external.room.temp","unit":"°C","enabled":true}]}`)
	put(t, externalFile, `{"room":{"temp":21.5}}`)
	list, err := newSampler().sensors()
	if err == nil || len(list) != 1 || list[0].v != 21.5 {
		t.Fatal(list, err)
	}
}

func TestReadableNames(t *testing.T) {
	raw := []byte(`{"coretemp-isa-0000":{"Package id 0":{"temp1_input":40},"Core 2":{"temp2_input":40},"Core 10":{"temp3_input":40}},
	"nct6775-isa-0290":{"+12V":{"in1_input":1},"Case fan":{"fan2_input":900},"fan3":{"fan3_input":900}},
	"other-isa-0001":{"Case fan":{"fan1_input":800},"power1":{"power1_input":5,"power1_average":4}}}`)
	list, err := sensorReadings(raw, map[string][]mapping{})
	must(t, err)
	var got []string
	for _, r := range list {
		got = append(got, r.Name)
	}
	slices.SortFunc(got, natural)
	want := []string{"+12V", "Case fan (nct6775-isa-0290)", "Case fan (other-isa-0001)", "Fan 3", "Power 1", "Power 1 average",
		"Processor core 2", "Processor core 10", "Processor temperature"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	if readable("k10temp-pci-00c3", "Tctl") != "Processor temperature" {
		t.Fatal("k10temp")
	}
	// The user's own name wins.
	list, err = sensorReadings(raw, map[string][]mapping{"coretemp-isa-0000.Package id 0.temp1_input": {{mapped{Name: "Die", Unit: "°C", Enabled: true}, "temperature"}}})
	must(t, err)
	if byID(list)["sensor.coretemp-isa-0000.Package id 0.temp1_input"].Name != "Die" {
		t.Fatal("the user's name")
	}
}

func at(t *testing.T, when int64) {
	t.Helper()
	old := wallClock
	wallClock = func() time.Time { return time.Unix(when, 0) }
	t.Cleanup(func() { wallClock = old })
}

// pointsOfDays counts the hourly points of the processor in a saved file.
func pointsOfDays(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	st, _, err := decode(bytes.NewReader(b))
	must(t, err)
	n := 0
	for _, count := range days(st) {
		n += count
	}
	return n
}

func TestNewestPointIsShownAndSaved(t *testing.T) {
	// shift%step is above half a step for every ring.
	shift, up := int64(1_799_996_400+2000), int64(5*3600+10)
	h := History{Live: newStore()}
	h.Live.Add(cpuMeta, 42, up)
	all := h.merged(up+shift, shift)
	for level, l := range levels {
		if got := values(curve(t, h, l.Name, up+shift, shift)); len(got) != 1 {
			t.Fatalf("%s shows %v", l.Name, got)
		}
		n := 0
		for _, v := range all.Series["cpu"].Rings[level].Avg {
			if v == v {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%s saves %d points", l.Name, n)
		}
	}
}

// hourly makes a saved history of 500 hourly points that ends before the time real.
func hourly(t *testing.T, dir string, real int64) {
	t.Helper()
	old := newStore()
	for i := int64(500); i > 0; i-- {
		old.Add(cpuMeta, 7, real-i*3600)
	}
	must(t, saveFile(dir, History{Live: newStore(), Past: old}.merged(real-3600, 0), real-3600, false))
}

func TestClockAheadDoesNotDestroyTheHistory(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	real := int64(now)
	hourly(t, s.folder, real)
	before := pointsOfDays(t, s.folder+"/"+fileName)
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	at(t, real+60*86400)
	s.d.keep(true)
	if got := pointsOfDays(t, s.folder+"/"+fileName+".old"); got != before {
		t.Fatalf("kept %d points of %d", got, before)
	}
	// Saving again does not replace what was kept.
	s.d.keep(true)
	if got := pointsOfDays(t, s.folder+"/"+fileName+".old"); got != before {
		t.Fatalf("the kept file was replaced: %d points", got)
	}
	// The next start, with the right clock: the file from the future is set aside, after a while.
	at(t, real)
	d := newDaemon()
	d.history.Live.Add(cpuMeta, 1, 990)
	d.keep(true)
	if !strings.Contains(d.saveState, "ahead of the server's clock") {
		t.Fatal(d.saveState)
	}
	put(t, procDir+"/uptime", "1901.00 1.0\n")
	d.keep(true)
	if d.saveState != "" || !strings.Contains(d.status().Note, ".future") {
		t.Fatalf("%q %q", d.saveState, d.status().Note)
	}
	_, saved, err := loadFile(s.folder)
	must(t, err)
	if saved != real {
		t.Fatal("not saved with the right time", saved-real)
	}
	if _, err := os.Stat(s.folder + "/" + fileName + ".future"); err != nil {
		t.Fatal(err)
	}
}

func TestClockNotSetTouchesNothing(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	hourly(t, s.folder, now)
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	at(t, 1000)
	s.d.keep(true)
	if !strings.Contains(s.d.saveState, "clock is not set") || s.d.loadedFrom != "" {
		t.Fatal(s.d.saveState)
	}
}

func TestOtherFolderStartsItsOwnState(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	s.d.keep(true)
	must(t, saveSettings(Settings{Folder: s.w + "/mnt/slow/b", Interval: 60, Card: []string{}}))
	s.d.readSettings()
	if st := s.d.status(); st.Saved != 0 || st.Loaded != 0 {
		t.Fatalf("times of the other folder: %d %d", st.Saved, st.Loaded)
	}
}

func TestOlderHistoryInTheNewFolderIsPutTogether(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	real := int64(now)
	at(t, real)
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	// Folder A holds a history; folder B an older one of another reading.
	hourly(t, s.folder, real)
	b := s.w + "/mnt/slow/b"
	other := newStore()
	other.Add(Meta{ID: "load", Name: "Load"}, 3, real-86400*3)
	must(t, saveFile(b, History{Live: newStore(), Past: other}.merged(real-86400*2, 0), real-86400*2, false))
	s.d.keep(true)
	before := pointsOfDays(t, s.folder+"/"+fileName)
	must(t, saveSettings(Settings{Folder: b, Interval: 60, Card: []string{}}))
	s.d.keep(true)
	st, _, err := loadFile(b)
	must(t, err)
	if st.Series["load"] == nil || st.Series["cpu"] == nil || pointsOfDays(t, b+"/"+fileName) != before+1 {
		t.Fatalf("lost: %d points, had %d and 1", pointsOfDays(t, b+"/"+fileName), before)
	}
}

func TestNewerFileIsLeftAlone(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	var file bytes.Buffer
	z := gzip.NewWriter(&file)
	// A later version with another shape.
	must(t, gob.NewEncoder(z).Encode(struct {
		Version int
		Series  string
	}{version + 1, "other"}))
	must(t, z.Close())
	put(t, s.folder+"/"+fileName, file.String())
	s.d.keep(true)
	s.d.keep(true)
	got, err := os.ReadFile(s.folder + "/" + fileName)
	must(t, err)
	if !bytes.Equal(got, file.Bytes()) || !strings.Contains(s.d.saveState, "newer version") {
		t.Fatalf("%q", s.d.saveState)
	}
}

func TestHangingSaveDoesNotStopTheReadings(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	put(t, procDir+"/meminfo", "MemTotal: 1000 kB\nMemAvailable: 400 kB\n")
	at(t, now)
	release, entered := make(chan struct{}), make(chan struct{})
	var once sync.Once
	limit = func(w io.Writer) io.Writer { once.Do(func() { close(entered) }); <-release; return w }
	t.Cleanup(func() { limit = func(x io.Writer) io.Writer { return x } })
	s.d.last(100 * time.Millisecond)
	<-entered
	put(t, procDir+"/uptime", "1100.00 1.0\n")
	at(t, now+100)
	done := make(chan struct{})
	go func() { s.d.round(time.Second); s.d.timed(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the readings wait for the save")
	}
	if s.d.history.Live.Series["mem.used"] == nil {
		t.Fatal("not read")
	}
	if st := s.d.status(); !strings.Contains(st.Saving, "has not come back since") {
		t.Fatal(st.Saving)
	}
	// The button answers at once, and a stop is bounded.
	_, err := s.d.answer(request{Op: "save"})
	must(t, err)
	s.d.last(100 * time.Millisecond)
	close(release)
	s.d.saving.Lock()
	s.d.saving.Unlock()
}

func TestSourceThatDoesNotComeBackIsSaid(t *testing.T) {
	s := newSleeper(t, "drive state is:  active/idle")
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	s.d.running["sensors"] = 900
	s.d.tick(time.Second)
	if got := strings.Join(s.d.status().Problems, ";"); !strings.Contains(got, "sensors: no answer for 100 seconds") {
		t.Fatal(got)
	}
}

func TestOldExternalFileIsAGap(t *testing.T) {
	world(t)
	put(t, externalFile, `{"room":{"temp":21.5}}`)
	set := map[string][]mapping{"mos-external.room.temp": {{mapped{Name: "Room", Enabled: true}, "other"}}}
	if len(external(set)) != 1 {
		t.Fatal("not read")
	}
	old := time.Now().Add(-externalAge - time.Minute)
	must(t, os.Chtimes(externalFile, old, old))
	if len(external(set)) != 0 {
		t.Fatal("an old file is still read")
	}
}

func TestFoldersOnTheWayStayUsable(t *testing.T) {
	w := world(t)
	must(t, os.MkdirAll(w+"/mnt/pool/share", 0o755))
	must(t, os.Chmod(w+"/mnt/pool/share", 0o777|os.ModeSetgid))
	d, err := openFolder(w+"/mnt/pool/share/apps/history", true)
	must(t, err)
	d.Close()
	up, err := os.Stat(w + "/mnt/pool/share/apps")
	must(t, err)
	own, err := os.Stat(w + "/mnt/pool/share/apps/history")
	must(t, err)
	if up.Mode()&(os.ModePerm|os.ModeSetgid) != 0o777|os.ModeSetgid || own.Mode().Perm() != 0o700 {
		t.Fatal(up.Mode(), own.Mode())
	}
}

func TestLogStaysShort(t *testing.T) {
	f, err := os.OpenFile(t.TempDir()+"/log", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	must(t, err)
	defer f.Close()
	l := shortLog{f}
	for range 200 {
		_, err := l.Write(bytes.Repeat([]byte("x"), 1000))
		must(t, err)
	}
	info, err := f.Stat()
	must(t, err)
	if info.Size() > logFull+1000 {
		t.Fatal(info.Size())
	}
}

// hdparmSays stands in for hdparm, with what it prints on each side and its exit code.
func hdparmSays(t *testing.T, w, stdout, stderr string, rc int) {
	t.Helper()
	must(t, os.WriteFile(w+"/bin/hdparm", []byte(fmt.Sprintf("#!/bin/sh\ncat <<'END'\n%s\nEND\ncat >&2 <<'END'\n%s\nEND\nexit %d\n", stdout, stderr, rc)), 0o755))
}

// What hdparm -C /dev/sda gave in the lab (run 252 and 258) for a disk that does
// not carry out the command.
const (
	noCommandOut = "\n/dev/sda:\n drive state is:  standby"
	noCommandErr = "SG_IO: bad/missing sense data, sb[]:  70 00 05 00 00 00 00 0a 00 00 00 00 20 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00"
)

func TestStandbyWithAnErrorIsNotAsleep(t *testing.T) {
	s := newSleeper(t, "")
	hdparmSays(t, s.w, noCommandOut, noCommandErr, 0)
	s.at(1000, 10)
	s.at(1015, 10)
	if !strings.Contains(s.d.saveState, "sda does not tell") {
		t.Fatalf("taken for an answer: %q", s.d.saveState)
	}
	s.at(1100, 12)
	if s.d.loadedFrom != s.folder {
		t.Fatalf("not read from a disk in use: %q", s.d.saveState)
	}
	s.at(1500, 13)
	if !s.took() {
		t.Fatal("not saved to a disk in use: " + s.d.saveState)
	}
}

func TestEveryAnswerOfHdparm(t *testing.T) {
	w := world(t)
	for state, want := range map[string]int{
		"active/idle": stateAwake, "idle": stateAwake, "NVcache_spinup": stateAwake,
		"standby": stateAsleep, "sleeping": stateAsleep, "NVcache_spindown": stateAsleep,
		"unknown": stateUnknown, "idle_a": stateUnknown, "": stateUnknown,
	} {
		hdparmSays(t, w, "\n/dev/sda:\n drive state is:  "+state, "", 0)
		if got := power("sda"); got != want {
			t.Errorf("%q: %d, not %d", state, got, want)
		}
		hdparmSays(t, w, "\n/dev/sda:\n drive state is:  "+state, noCommandErr, 0)
		if got := power("sda"); got != stateUnknown {
			t.Errorf("%q with an error: %d", state, got)
		}
	}
}

func TestDiskInUseIsAwakeWhateverItSays(t *testing.T) {
	s := newSleeper(t, "drive state is:  standby")
	s.at(1000, 10)
	s.at(1100, 10)
	if s.d.loadedFrom != "" || !strings.Contains(s.d.saveState, "asleep") {
		t.Fatalf("an unused sleeping disk: %q", s.d.saveState)
	}
	s.at(1115, 11)
	if s.d.loadedFrom != s.folder {
		t.Fatalf("not read from a disk that others use: %q", s.d.saveState)
	}
	// Our own use is no such sign.
	s.d.lastTry = -1e9
	s.at(1130, 20)
	if s.took() {
		t.Fatal("our own reading was taken for use")
	}
	s.at(1500, 21)
	if !s.took() {
		t.Fatal("not saved to a disk in use: " + s.d.saveState)
	}
}

func TestTwoDisksOneTellsOneDoesNot(t *testing.T) {
	w := world(t)
	disk(t, "sda", true)
	disk(t, "sdb", true)
	pool := w + "/mnt/pool"
	put(t, procDir+"/mounts", "a:b "+pool+" fuse.mergerfs rw 0 0\n"+
		devDir+"/sda "+w+"/mergerfs/pool/disk1 xfs rw 0 0\n"+devDir+"/sdb "+w+"/mergerfs/pool/disk2 xfs rw 0 0\n")
	// sda answers, sdb does not carry out the command.
	answer := func(sda string) {
		must(t, os.WriteFile(w+"/bin/hdparm", []byte("#!/bin/sh\necho ' drive state is:  '\"$(case $2 in */sda) echo "+sda+";; *) echo standby; echo 'SG_IO: bad/missing sense data' >&2;; esac)\"\n"), 0o755))
	}
	for _, c := range []struct {
		sda  string
		busy []string
		want string
	}{
		{"active/idle", nil, "sdb does not tell"},
		{"active/idle", []string{"sda"}, "sdb does not tell"},
		{"active/idle", []string{"sdb"}, ""},
		{"standby", []string{"sdb"}, "sda is asleep"},
		{"standby", []string{"sda"}, "sdb does not tell"},
		{"standby", []string{"sda", "sdb"}, ""},
	} {
		answer(c.sda)
		busy := map[string]bool{}
		for _, d := range c.busy {
			busy[d] = true
		}
		got := ""
		if err := allAwake(pool+"/h", busy); err != nil {
			got = err.Error()
		}
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("sda %s, used %v: %q, want %q", c.sda, c.busy, got, c.want)
		}
	}
}

func TestTheNextSamplerReadsRightAfterOurSave(t *testing.T) {
	s := newSleeper(t, "drive state is:  standby")
	must(t, os.MkdirAll(runDir, 0o700))
	put(t, procDir+"/uptime", "1000.00 1.0\n")
	s.d.keep(true) // the save at a stop or an update
	next := func(up int) *daemon {
		put(t, procDir+"/uptime", strconv.Itoa(up)+".00 1.0\n")
		must(t, os.RemoveAll(s.w+"/hdparm.calls"))
		standIn(t, s.w, "hdparm", "drive state is:  standby")
		d := newDaemon()
		d.keep(false)
		return d
	}
	if d := next(1030); d.loadedFrom != s.folder || calls(s.w, "hdparm") != "" {
		t.Fatalf("asked %q: %q", calls(s.w, "hdparm"), d.saveState)
	}
	if d := next(1000 + settle); d.loadedFrom != "" || calls(s.w, "hdparm") == "" {
		t.Fatalf("long after the save the disk is asked: %q", d.saveState)
	}
	// A pool that is gone is not touched on the strength of the note.
	put(t, procDir+"/mounts", "")
	if d := next(1030); d.loadedFrom != "" || !strings.Contains(d.saveState, "no pool is mounted") {
		t.Fatalf("no pool: %q", d.saveState)
	}
}

// The package brings no settings file: the defaults are in the program.
func TestDefaultsAreInTheProgram(t *testing.T) {
	if _, err := os.Stat("settings.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a settings.json in the source: ", err)
	}
	world(t)
	got, err := loadSettings()
	must(t, err)
	if got.Folder != "" || got.Interval != defaultInterval || got.Anyway || len(got.Card) != 0 {
		t.Fatalf("defaults: %+v", got)
	}
}
