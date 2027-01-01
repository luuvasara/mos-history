package main

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// The history is kept in rings of fixed size, one per period, so memory and the
// saved file cannot grow. Old readings survive only in the coarser rings.
var levels = [...]struct {
	Name  string
	Step  int64 // seconds per point
	Slots int64
}{
	{"1h", 15, 240},
	{"24h", 120, 720},
	{"7d", 900, 672},
	{"30d", 3600, 720},
}

const (
	maxSeries = 256
	// slotsPerSeries is the sum of the Slots above; each holds three numbers.
	slotsPerSeries = 240 + 720 + 672 + 720
)

// Meta says what a series is. A mark is nil where the source gives none.
type Meta struct {
	ID    string   `json:"id"`
	Group string   `json:"group"`
	Name  string   `json:"name"`
	Unit  string   `json:"unit"`
	Total float64  `json:"total,omitempty"`
	Low   *float64 `json:"low,omitempty"`
	High  *float64 `json:"high,omitempty"`
	Crit  *float64 `json:"crit,omitempty"`
	// Mapped: the name was given in MOS's sensor settings.
	Mapped bool `json:"mapped,omitempty"`
	// Readings and marks are kept as the source gives them. MOS's conversion,
	// gain*reading+offset, is applied when they are shown, so a changed unit or
	// scaling never mixes values. A gain of 0 means no conversion.
	Gain   float64 `json:"-"`
	Offset float64 `json:"-"`
}

func (m Meta) convert(v float64) float64 {
	if m.Gain == 0 {
		return v
	}
	return m.Gain*v + m.Offset
}

// value is a kept reading as it is shown. What cannot be shown is a gap.
func (m Meta) value(v float32) float32 {
	y := m.convert(float64(v))
	if math.IsInf(y, 0) || math.Abs(y) > math.MaxFloat32 {
		return nan
	}
	return float32(y)
}

// shown is the series with its marks converted like its readings.
func (m Meta) shown() Meta {
	if m.Gain == 0 {
		return m
	}
	mark := func(p *float64) *float64 {
		if p == nil {
			return nil
		}
		v := math.Round(m.convert(*p)*1000) / 1000
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		return &v
	}
	low, high := m.Low, m.High
	if m.Gain < 0 {
		low, high = high, low
	}
	m.Low, m.High, m.Crit = mark(low), mark(high), mark(m.Crit)
	return m
}

// keepMapped: a name from MOS's sensor settings stays when the sensor is taken
// out there, together with the unit and the conversion that belong to it.
func keepMapped(old, m Meta) Meta {
	if old.Mapped && !m.Mapped {
		m.Name, m.Group, m.Unit, m.Gain, m.Offset, m.Mapped = old.Name, old.Group, old.Unit, old.Gain, old.Offset, true
	}
	return m
}

type Ring struct {
	Min, Avg, Max []float32
	// The point being filled and how many readings it holds.
	Slot  int64
	Count int32
}

type Series struct {
	Meta  Meta
	Seen  int64 // time of the last reading, on the store's clock
	Last  float32
	Rings [len(levels)]Ring
}

// Store is a set of series on one clock: seconds since boot for what this run
// reads, Unix seconds for what was loaded from the file.
type Store struct {
	Series map[string]*Series
	Head   [len(levels)]int64 // newest point of each ring
}

func newStore() *Store { return &Store{Series: map[string]*Series{}} }

var nan = float32(math.NaN())

func empty(n int64) []float32 {
	v := make([]float32, n)
	for i := range v {
		v[i] = nan
	}
	return v
}

func newSeries(m Meta) *Series {
	s := &Series{Meta: m}
	for i, l := range levels {
		s.Rings[i] = Ring{Min: empty(l.Slots), Avg: empty(l.Slots), Max: empty(l.Slots), Slot: -1}
	}
	return s
}

// advance empties the points between the newest one and slot: what was not
// written stays a gap, never a zero.
func (st *Store) advance(level int, slot int64) {
	n := levels[level].Slots
	for p := max(st.Head[level]+1, slot-n+1); p <= slot; p++ {
		i := mod(p, n)
		for _, s := range st.Series {
			r := &s.Rings[level]
			r.Min[i], r.Avg[i], r.Max[i] = nan, nan, nan
		}
	}
	st.Head[level] = max(st.Head[level], slot)
}

func mod(a, n int64) int64 { return ((a % n) + n) % n }

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// room makes place for a new series when there are too many: the one that was
// silent longest goes, if it was silent for more than an hour.
func (st *Store) room(now int64) bool {
	if len(st.Series) < maxSeries {
		return true
	}
	var old *Series
	for _, s := range st.Series {
		if old == nil || s.Seen < old.Seen {
			old = s
		}
	}
	if now-old.Seen < 3600 {
		return false
	}
	delete(st.Series, old.Meta.ID)
	return true
}

// Add puts one reading, taken at t, into every ring.
func (st *Store) Add(m Meta, v float64, t int64) {
	if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > math.MaxFloat32 {
		return
	}
	s := st.Series[m.ID]
	if s == nil {
		if !st.room(t) {
			return
		}
		s = newSeries(m)
		st.Series[m.ID] = s
	}
	f := float32(v)
	s.Meta, s.Seen, s.Last = keepMapped(s.Meta, m), t, f
	for level, l := range levels {
		slot := floorDiv(t, l.Step)
		if slot <= st.Head[level]-l.Slots {
			continue
		}
		st.advance(level, slot)
		r := &s.Rings[level]
		i := mod(slot, l.Slots)
		if r.Slot != slot || math.IsNaN(float64(r.Avg[i])) {
			r.Slot, r.Count = slot, 1
			r.Min[i], r.Avg[i], r.Max[i] = f, f, f
			continue
		}
		r.Count++
		r.Min[i] = min(r.Min[i], f)
		r.Max[i] = max(r.Max[i], f)
		r.Avg[i] += (f - r.Avg[i]) / float32(r.Count)
	}
}

// get is the point of a series at slot, or NaN.
func (st *Store) get(s *Series, level int, slot int64) (lo, avg, hi float32) {
	n := levels[level].Slots
	if s == nil || slot > st.Head[level] || slot <= st.Head[level]-n {
		return nan, nan, nan
	}
	i := mod(slot, n)
	r := &s.Rings[level]
	return r.Min[i], r.Avg[i], r.Max[i]
}

// History is what this run has read (live, on the boot clock) over what an
// earlier one saved (past, on the wall clock). The wall clock may jump, ex.
// when the time is set from the network after a start with a wrong clock: live
// readings are placed on it only when they are shown or saved, so they move
// with it and nothing is torn apart.
type History struct {
	Live *Store
	Past *Store
}

// point is what is known at a wall clock slot: this run's reading, else the saved one.
func (h History) point(id string, level int, wallSlot, shift int64) (lo, avg, hi float32) {
	step := levels[level].Step
	// shift is wall time minus boot time. Rounded down, so that the newest
	// reading never lands after the present.
	k := floorDiv(shift, step)
	lo, avg, hi = h.Live.get(h.Live.Series[id], level, wallSlot-k)
	if math.IsNaN(float64(avg)) && h.Past != nil {
		return h.Past.get(h.Past.Series[id], level, wallSlot)
	}
	return lo, avg, hi
}

// metas lists every series, sorted, with when it was last read (wall time).
func (h History) metas(shift int64) []Listed {
	out := map[string]Listed{}
	if h.Past != nil {
		for id, s := range h.Past.Series {
			out[id] = Listed{Meta: s.Meta, Seen: s.Seen}
		}
	}
	for id, s := range h.Live.Series {
		m := s.Meta
		if old, ok := out[id]; ok {
			m = keepMapped(old.Meta, m)
		}
		out[id] = Listed{Meta: m, Seen: s.Seen + shift}
	}
	list := make([]Listed, 0, len(out))
	for _, l := range out {
		list = append(list, l)
	}
	slices.SortFunc(list, func(a, b Listed) int {
		if c := strings.Compare(a.Group, b.Group); c != 0 {
			return c
		}
		if c := natural(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return list
}

// natural orders names with numbers by their value: core 2 before core 10.
func natural(a, b string) int {
	digits := func(s string) (string, string) {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return s[:i], s[i:]
	}
	for a != "" && b != "" {
		x, restA := digits(a)
		y, restB := digits(b)
		if x != "" && y != "" {
			x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if c := cmp.Or(cmp.Compare(len(x), len(y)), strings.Compare(x, y)); c != 0 {
				return c
			}
			a, b = restA, restB
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

// combine is the held saved history with a file's: every series of both, and at
// each point the file's reading where it has one.
func combine(held, file *Store) *Store {
	if held == nil {
		return file
	}
	out := newStore()
	var list []*Series
	for level := range levels {
		out.Head[level] = max(held.Head[level], file.Head[level])
	}
	for id, s := range file.Series {
		meta, seen := s.Meta, s.Seen
		if o := held.Series[id]; o != nil && o.Seen > seen {
			meta, seen = keepMapped(s.Meta, o.Meta), o.Seen
		}
		list = append(list, &Series{Meta: meta, Seen: seen})
	}
	for id, s := range held.Series {
		if file.Series[id] == nil {
			list = append(list, &Series{Meta: s.Meta, Seen: s.Seen})
		}
	}
	slices.SortFunc(list, func(a, b *Series) int { return cmp.Compare(b.Seen, a.Seen) })
	for _, s := range list[:min(len(list), maxSeries)] {
		n := newSeries(s.Meta)
		n.Seen = s.Seen
		id := s.Meta.ID
		for level, l := range levels {
			r := &n.Rings[level]
			for p := out.Head[level] - l.Slots + 1; p <= out.Head[level]; p++ {
				lo, avg, hi := file.get(file.Series[id], level, p)
				if math.IsNaN(float64(avg)) {
					lo, avg, hi = held.get(held.Series[id], level, p)
				}
				i := mod(p, l.Slots)
				r.Min[i], r.Avg[i], r.Max[i] = lo, avg, hi
			}
		}
		out.Series[id] = n
	}
	return out
}

// days counts the points of the longest ring by their time.
func days(st *Store) map[int64]int {
	out := map[int64]int{}
	if st == nil {
		return out
	}
	level := len(levels) - 1
	for _, s := range st.Series {
		for p := st.Head[level] - levels[level].Slots + 1; p <= st.Head[level]; p++ {
			if _, avg, _ := st.get(s, level, p); !math.IsNaN(float64(avg)) {
				out[p]++
			}
		}
	}
	return out
}

// mostExpires says whether a write whose longest ring ends at head would leave
// out most of the points in the file, as too old. A clock far ahead does that.
func mostExpires(file map[int64]int, head int64) bool {
	var all, gone int
	for p, n := range file {
		all += n
		if p <= head-levels[len(levels)-1].Slots {
			gone += n
		}
	}
	return gone*2 > all
}

type Listed struct {
	Meta
	Seen int64 `json:"seen"`
}

// merged is both stores on the wall clock, for the file. Series not read for
// longer than the longest ring are dropped; of too many, those read last stay.
func (h History) merged(now, shift int64) *Store {
	out := newStore()
	longest := levels[len(levels)-1]
	list := h.metas(shift)
	slices.SortStableFunc(list, func(a, b Listed) int { return cmp.Compare(b.Seen, a.Seen) })
	for _, l := range list {
		if now-l.Seen > longest.Step*longest.Slots || len(out.Series) >= maxSeries {
			continue
		}
		s := newSeries(l.Meta)
		s.Seen = l.Seen
		out.Series[l.ID] = s
	}
	for level, lv := range levels {
		head := floorDiv(now, lv.Step)
		out.Head[level] = head
		for id, s := range out.Series {
			for p := head - lv.Slots + 1; p <= head; p++ {
				i := mod(p, lv.Slots)
				r := &s.Rings[level]
				r.Min[i], r.Avg[i], r.Max[i] = h.point(id, level, p, shift)
			}
		}
	}
	return out
}
