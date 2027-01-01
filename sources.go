package main

// What is read. Everything comes from /proc, /sys, MOS's own files, the UPS
// server and the file systems' own counts in memory: nothing is read from a
// disk. The kernel's disk temperature sensors (drivetemp, nvme) send a command
// to the drive when read, so they are never asked.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type reading struct {
	Meta
	v float64
}

func ptr(v float64) *float64 { return &v }

// counters turns ever growing counts into rates.
type counters struct {
	at     float64
	values map[string]uint64
}

type sampler struct {
	cpuTotal, cpuIdle uint64
	net               counters

	mu   sync.Mutex
	busy map[string]bool // mounts whose size call has not come back
}

func newSampler() *sampler { return &sampler{busy: map[string]bool{}} }

func (s *sampler) cpu() ([]reading, error) {
	b, err := os.ReadFile(proc("stat"))
	if err != nil {
		return nil, err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 6 || f[0] != "cpu" {
		return nil, errors.New("/proc/stat has no cpu line")
	}
	var total, idle uint64
	for i, v := range f[1:min(len(f), 9)] {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return nil, err
		}
		total += n
		if i == 3 || i == 4 {
			idle += n
		}
	}
	var out []reading
	if s.cpuTotal != 0 && total > s.cpuTotal {
		busy := 100 * (1 - float64(int64(idle-s.cpuIdle))/float64(total-s.cpuTotal))
		out = append(out, reading{Meta{ID: "cpu", Group: "processor", Name: "Processor use", Unit: "%"}, math.Max(0, math.Min(100, busy))})
	}
	s.cpuTotal, s.cpuIdle = total, idle
	if b, err := os.ReadFile(proc("loadavg")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil {
				out = append(out, reading{Meta{ID: "load", Group: "processor", Name: "Load (1 minute)"}, v})
			}
		}
	}
	return out, nil
}

// table reads "name value" lines, ex. /proc/meminfo, with the number at column col.
func table(path string, col int) (map[string]float64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > col {
			if v, err := strconv.ParseFloat(f[col], 64); err == nil {
				out[strings.TrimSuffix(f[0], ":")] = v
			}
		}
	}
	return out, nil
}

func (s *sampler) memory() ([]reading, error) {
	kb, err := table(proc("meminfo"), 1)
	if err != nil {
		return nil, err
	}
	total := kb["MemTotal"] * 1024
	available, ok := kb["MemAvailable"]
	if total == 0 || !ok {
		return nil, errors.New("/proc/meminfo has no total or available memory")
	}
	out := []reading{{Meta{ID: "mem.used", Group: "memory", Name: "Memory used", Unit: "B", Total: total}, total - available*1024}}
	if t := kb["SwapTotal"] * 1024; t > 0 {
		out = append(out, reading{Meta{ID: "swap.used", Group: "memory", Name: "Swap used", Unit: "B", Total: t}, t - kb["SwapFree"]*1024})
	}
	if arc, err := table(proc("spl", "kstat", "zfs", "arcstats"), 2); err == nil && arc["size"] > 0 {
		out = append(out, reading{Meta{ID: "mem.arc", Group: "memory", Name: "ZFS cache", Unit: "B", Total: total}, arc["size"]})
	}
	return out, nil
}

// network gives the rates of the physical ports: bridges and container
// interfaces would count the same bytes again.
func (s *sampler) network(uptime float64) ([]reading, error) {
	all, err := os.ReadDir(sysfs("class", "net"))
	if err != nil {
		return nil, err
	}
	now := counters{at: uptime, values: map[string]uint64{}}
	var out []reading
	for _, e := range all {
		dir := sysfs("class", "net", e.Name())
		if _, err := os.Stat(filepath.Join(dir, "device")); err != nil {
			continue
		}
		for _, d := range []struct{ dir, word string }{{"rx", "received"}, {"tx", "sent"}} {
			n, err := strconv.ParseUint(sysValue(filepath.Join(dir, "statistics", d.dir+"_bytes")), 10, 64)
			if err != nil || n == 0 {
				continue
			}
			id := "net." + e.Name() + "." + d.dir
			now.values[id] = n
			old, ok := s.net.values[id]
			// A counter that went back was reset: no rate for that step.
			if ok && n >= old && uptime > s.net.at {
				out = append(out, reading{Meta{ID: id, Group: "network", Name: e.Name() + " " + d.word, Unit: "B/s"}, float64(n-old) / (uptime - s.net.at)})
			}
		}
	}
	s.net = now
	return out, nil
}

var chipName = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// chips are the sensor chips that may be asked: all but those that are disks.
// The answer is a pattern per chip kind, ex. "coretemp-*".
func chips() ([]string, error) {
	all, err := os.ReadDir(sysfs("class", "hwmon"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	use, disk := map[string]bool{}, map[string]bool{"drivetemp": true, "nvme": true}
	for _, e := range all {
		dir := sysfs("class", "hwmon", e.Name())
		name := sysValue(filepath.Join(dir, "name"))
		if name == "" {
			name = sysValue(filepath.Join(dir, "device", "name"))
		}
		if !chipName.MatchString(name) {
			continue
		}
		// A sensor that hangs on a SCSI or SATA disk, whatever its driver is called.
		if real, err := filepath.EvalSymlinks(filepath.Join(dir, "device")); err == nil && strings.Contains(real, "/target") {
			disk[name] = true
			continue
		}
		use[name] = true
	}
	var out []string
	for name := range use {
		if !disk[name] {
			out = append(out, name+"-*")
		}
	}
	slices.Sort(out)
	return out, nil
}

// mapped is one entry of MOS's sensor settings.
type mapped struct {
	Name       string  `json:"name"`
	Source     string  `json:"source"`
	Unit       string  `json:"unit"`
	Enabled    bool    `json:"enabled"`
	Multiplier float64 `json:"multiplier"`
	Divisor    float64 `json:"divisor"`
	Transform  string  `json:"transform"`
	Range      *struct {
		Min float64 `json:"min"`
		Max float64 `json:"max"`
	} `json:"value_range"`
}

func (m mapped) percentage() bool {
	return m.Transform == "percentage" && m.Range != nil && m.Range.Max != 0 && m.Range.Max != m.Range.Min
}

func (m mapped) scale(v float64) float64 {
	if m.Multiplier != 0 {
		v *= m.Multiplier
	}
	if m.Divisor != 0 {
		v /= m.Divisor
	}
	return v
}

type mapping struct {
	mapped
	group string
}

// mosSensors is MOS's sensor settings by source. A source may have two entries,
// ex. a fan's speed and its share of the highest speed.
func mosSensors() (map[string][]mapping, error) {
	out := map[string][]mapping{}
	b, err := os.ReadFile(sensorsFile())
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var groups map[string]json.RawMessage
	if err := json.Unmarshal(b, &groups); err != nil {
		return out, fmt.Errorf("MOS's sensor settings cannot be read: %w", err)
	}
	for _, g := range []string{"temperature", "voltage", "fan", "power", "psu", "other"} {
		var list []mapped
		if len(groups[g]) == 0 || json.Unmarshal(groups[g], &list) != nil {
			continue
		}
		for _, m := range list {
			key := strings.ReplaceAll(m.Source, `\.`, ".")
			group := g
			if g == "psu" {
				group = "power"
			}
			out[key] = append(out[key], mapping{m, group})
		}
	}
	return out, nil
}

var input = regexp.MustCompile(`^(temp|fan|in|power|curr)[0-9]+_(input|average)$`)

var kinds = map[string]struct{ group, unit string }{
	"temp": {"temperature", "°C"}, "fan": {"fan", "RPM"}, "in": {"voltage", "V"}, "power": {"power", "W"}, "curr": {"other", "A"},
}

// marks are the limits the chip itself gives. Chips also answer nonsense, ex.
// 65261.8 or a lower limit above the upper one: those are left out.
func marks(kind string, feature map[string]any, key string) (low, high, crit *float64) {
	base := key[:strings.LastIndexByte(key, '_')]
	get := func(suffix string) (float64, bool) {
		v, ok := feature[base+suffix].(float64)
		return v, ok
	}
	lo, okLo := get("_min")
	hi, okHi := get("_max")
	cr, okCr := get("_crit")
	switch kind {
	case "temp":
		if okHi && hi > 20 && hi <= 150 {
			high = ptr(hi)
		}
		if okCr && cr > 20 && cr <= 150 && (high == nil || cr >= hi) {
			crit = ptr(cr)
		}
	case "fan":
		if okLo && lo > 0 && lo < 100000 {
			low = ptr(lo)
		}
	case "in":
		if okLo && okHi && lo > 0 && hi > lo && hi < 1000 {
			low, high = ptr(lo), ptr(hi)
		}
	case "power", "curr":
		if okCr && cr > 0 {
			crit = ptr(cr)
		}
		if okHi && hi > 0 && (crit == nil || hi <= cr) {
			high = ptr(hi)
		}
	}
	return low, high, crit
}

// sensorReadings turns the answer of `sensors -j` into readings, named and
// scaled as MOS's sensor settings say.
func sensorReadings(raw []byte, set map[string][]mapping) ([]reading, error) {
	// Asked for several chips by name, sensors prints one JSON object per name,
	// one after the other, and an empty one for a name it does not find.
	tree := map[string]map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	for n := 0; ; n++ {
		var part map[string]map[string]any
		err := dec.Decode(&part)
		if err == io.EOF && n > 0 {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("the answer of sensors cannot be read: %w", err)
		}
		for chip, features := range part {
			tree[chip] = features
		}
	}
	var out []reading
	// Where a name is ours and not the user's, the chip it came from.
	ours := map[int]string{}
	for chip, features := range tree {
		for label, f := range features {
			feature, ok := f.(map[string]any)
			if !ok {
				continue
			}
			for key, value := range feature {
				v, ok := value.(float64)
				match := input.FindStringSubmatch(key)
				if !ok || match == nil {
					continue
				}
				kind := match[1]
				if kind == "temp" && (v < -60 || v > 200) {
					continue
				}
				source := chip + "." + label + "." + key
				k := kinds[kind]
				low, high, crit := marks(kind, feature, key)
				name := readable(chip, label)
				// A chip may give a momentary value and its own average.
				if _, both := feature[strings.TrimSuffix(key, "average")+"input"]; both && strings.HasSuffix(key, "_average") {
					name += " average"
				}
				entries := set[source]
				if len(entries) == 0 {
					ours[len(out)] = chip
					out = append(out, reading{Meta{ID: "sensor." + source, Group: k.group, Name: name, Unit: k.unit, Low: low, High: high, Crit: crit}, v})
					continue
				}
				for _, m := range entries {
					// Switched off in MOS: not recorded.
					if !m.Enabled {
						continue
					}
					if m.Name == "" {
						m.Name = name
					}
					out = append(out, mappedReading(source, m, v, low, high, crit))
				}
			}
		}
	}
	// The chip is named only where two readings would read the same.
	count := map[string]int{}
	for _, r := range out {
		count[r.Name]++
	}
	for i, chip := range ours {
		if count[out[i].Name] > 1 {
			out[i].Name += " (" + chip + ")"
		}
	}
	return out, nil
}

var numbered = regexp.MustCompile(`^(temp|fan|in|power|curr)([0-9]+)$`)

var words = map[string]string{"temp": "Temperature", "fan": "Fan", "in": "Voltage", "power": "Power", "curr": "Current"}

// readable is the name of a sensor the user has not named.
func readable(chip, label string) string {
	kind, _, _ := strings.Cut(chip, "-")
	switch {
	case kind == "coretemp" && strings.HasPrefix(label, "Package id "), kind == "k10temp" && label == "Tctl":
		return "Processor temperature"
	case kind == "coretemp" && strings.HasPrefix(label, "Core "):
		return "Processor core " + strings.TrimPrefix(label, "Core ")
	}
	if m := numbered.FindStringSubmatch(label); m != nil {
		return words[m[1]] + " " + m[2]
	}
	return label
}

func mappedReading(source string, m mapping, v float64, low, high, crit *float64) reading {
	gain := m.scale(1)
	meta := Meta{ID: "sensor." + source, Group: m.group, Name: m.Name, Unit: m.Unit, Mapped: true, Gain: gain}
	if m.percentage() {
		meta.ID += ".percent"
		share := 100 / (m.Range.Max - m.Range.Min)
		meta.Gain, meta.Offset = gain*share, -m.Range.Min*share
		return reading{meta, v}
	}
	meta.Low, meta.High, meta.Crit = low, high, crit
	return reading{meta, v}
}

func (s *sampler) sensors() ([]reading, error) {
	set, setErr := mosSensors()
	var out []reading
	names, err := chips()
	if err != nil {
		return external(set), err
	}
	// Never without names: a bare "sensors -j" would read the disks' sensors too.
	if len(names) > 0 {
		raw, err := command(10*time.Second, "sensors", append([]string{"-j"}, names...)...)
		// What other programs report does not depend on sensors.
		if err != nil {
			return external(set), fmt.Errorf("sensors does not answer: %w", err)
		}
		if out, err = sensorReadings([]byte(raw), set); err != nil {
			return external(set), err
		}
	}
	return append(out, external(set)...), setErr
}

const externalAge = 5 * time.Minute

// external are the readings other programs leave for MOS in a file.
func external(set map[string][]mapping) []reading {
	// A file its writer has stopped renewing is a gap, not the same values for ever.
	if info, err := os.Stat(externalFile); err != nil || time.Since(info.ModTime()) > externalAge {
		return nil
	}
	b, err := os.ReadFile(externalFile)
	if err != nil {
		return nil
	}
	var tree any
	if json.Unmarshal(b, &tree) != nil {
		return nil
	}
	var out []reading
	for source, entries := range set {
		path, ok := strings.CutPrefix(source, "mos-external.")
		if !ok {
			continue
		}
		at := tree
		for _, p := range strings.Split(path, ".") {
			node, _ := at.(map[string]any)
			at = node[p]
		}
		v, ok := at.(float64)
		if !ok {
			continue
		}
		for _, m := range entries {
			if m.Enabled {
				out = append(out, mappedReading(source, m, v, nil, nil, nil))
			}
		}
	}
	return out
}

var upsPart = regexp.MustCompile(`^[A-Za-z0-9_.:][A-Za-z0-9_.:-]*$`)

// ups asks the UPS server MOS is set to use, as MOS does.
func (s *sampler) ups() ([]reading, error) {
	b, err := os.ReadFile(nutFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var model struct {
		Enabled bool   `json:"enabled"`
		Mode    string `json:"mode"`
		Monitor struct {
			Name string      `json:"upsname"`
			Host string      `json:"host"`
			Port json.Number `json:"port"`
		} `json:"monitor"`
	}
	if err := json.Unmarshal(b, &model); err != nil {
		return nil, fmt.Errorf("MOS's UPS settings cannot be read: %w", err)
	}
	if !model.Enabled || model.Mode == "none" {
		return nil, nil
	}
	name, host, port := or(model.Monitor.Name, "ups"), or(model.Monitor.Host, "127.0.0.1"), or(model.Monitor.Port.String(), "3493")
	if !upsPart.MatchString(name) || !upsPart.MatchString(host) || !upsPart.MatchString(port) {
		return nil, errors.New("MOS's UPS settings name a UPS that cannot be asked")
	}
	out, err := command(8*time.Second, "upsc", name+"@"+host+":"+port)
	if err != nil {
		return nil, fmt.Errorf("the UPS does not answer: %w", err)
	}
	return upsReadings(out), nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func upsReadings(out string) []reading {
	vars := map[string]float64{}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if n, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			vars[strings.TrimSpace(k)] = n
		}
	}
	mark := func(k string) *float64 {
		if v, ok := vars[k]; ok && v > 0 {
			return ptr(v)
		}
		return nil
	}
	var list []reading
	for _, r := range []struct {
		key  string
		meta Meta
	}{
		{"ups.load", Meta{ID: "ups.load", Name: "UPS load", Unit: "%"}},
		{"battery.charge", Meta{ID: "ups.charge", Name: "UPS battery charge", Unit: "%", Low: mark("battery.charge.low")}},
		{"battery.runtime", Meta{ID: "ups.runtime", Name: "UPS runtime left", Unit: "s", Low: mark("battery.runtime.low")}},
		{"input.voltage", Meta{ID: "ups.input", Name: "UPS input voltage", Unit: "V", Low: mark("input.transfer.low"), High: mark("input.transfer.high")}},
		{"output.voltage", Meta{ID: "ups.output", Name: "UPS output voltage", Unit: "V"}},
		{"ups.realpower", Meta{ID: "ups.power", Name: "UPS power", Unit: "W"}},
	} {
		if v, ok := vars[r.key]; ok {
			r.meta.Group = "ups"
			list = append(list, reading{r.meta, v})
		}
	}
	return list
}

var poolName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// within runs a call that may hang, ex. on a pool that does not answer. While
// one is out for a key no other is started.
func (s *sampler) within(key string, d time.Duration, f func() (float64, float64, error)) (float64, float64, error) {
	s.mu.Lock()
	if s.busy[key] {
		s.mu.Unlock()
		return 0, 0, errors.New("no answer yet")
	}
	s.busy[key] = true
	s.mu.Unlock()
	type result struct {
		a, b float64
		err  error
	}
	done := make(chan result, 1)
	go func() {
		a, b, err := f()
		s.mu.Lock()
		delete(s.busy, key)
		s.mu.Unlock()
		done <- result{a, b, err}
	}()
	select {
	case r := <-done:
		return r.a, r.b, r.err
	case <-time.After(d):
		return 0, 0, errors.New("no answer in time")
	}
}

// pools is the used space of MOS's mounted pools. The kernel answers from
// memory; a pool that is not mounted is not touched.
func (s *sampler) pools() ([]reading, error) {
	b, err := os.ReadFile(poolsFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []struct {
		Name   string `json:"name"`
		Type   string `json:"type"`
		Config struct {
			Alert struct {
				Warning float64 `json:"warning"`
			} `json:"usage_alert"`
		} `json:"config"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("MOS's pool list cannot be read: %w", err)
	}
	table, err := mounts()
	if err != nil {
		return nil, err
	}
	var out []reading
	var problem error
	for _, p := range list {
		if !poolName.MatchString(p.Name) {
			continue
		}
		point := filepath.Join(mntDir, p.Name)
		var fstype string
		for _, m := range table {
			if m.point == point {
				fstype = m.fstype
			}
		}
		if fstype == "" || fstype == "autofs" {
			continue
		}
		total, used, err := s.within(point, 8*time.Second, func() (float64, float64, error) { return space(p.Name, point, fstype) })
		if err != nil {
			problem = fmt.Errorf("pool %s: %w", p.Name, err)
			continue
		}
		if total <= 0 {
			continue
		}
		m := Meta{ID: "pool." + p.Name, Group: "pool", Name: "Pool " + p.Name + " used", Unit: "B", Total: total}
		if w := p.Config.Alert.Warning; w > 0 && w <= 100 {
			m.High = ptr(math.Round(total * w / 100))
		}
		out = append(out, reading{m, used})
	}
	return out, problem
}

func space(name, point, fstype string) (total, used float64, err error) {
	if fstype == "zfs" {
		// statfs of a ZFS root does not count its child datasets.
		out, err := command(8*time.Second, "zfs", "list", "-H", "-p", "-o", "used,avail", name)
		if err != nil {
			return 0, 0, err
		}
		f := strings.Fields(out)
		if len(f) != 2 {
			return 0, 0, errors.New("zfs gave no sizes")
		}
		u, err1 := strconv.ParseFloat(f[0], 64)
		a, err2 := strconv.ParseFloat(f[1], 64)
		return u + a, u, errors.Join(err1, err2)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(point, &st); err != nil {
		return 0, 0, err
	}
	// Blocks are counted in fragments where the file system says their size.
	size := float64(st.Frsize)
	if size <= 0 {
		size = float64(st.Bsize)
	}
	return float64(st.Blocks) * size, float64(st.Blocks-st.Bfree) * size, nil
}
