package main

import (
	"errors"
	"math"
)

// Curve is one series over one period. A nil number is a gap.
type Curve struct {
	Listed
	Min     []*float32 `json:"min"`
	Avg     []*float32 `json:"avg"`
	Max     []*float32 `json:"max"`
	Now     *float32   `json:"now"`
	Lowest  *float32   `json:"lowest"`
	Mean    *float32   `json:"mean"`
	Highest *float32   `json:"highest"`
}

type Answer struct {
	Range  string  `json:"range"`
	Start  int64   `json:"start"` // Unix seconds of the first point
	Step   int64   `json:"step"`
	End    int64   `json:"end"`
	Series []Curve `json:"series"`
}

const maxCurves = 8

func number(v float32) *float32 {
	if math.IsNaN(float64(v)) {
		return nil
	}
	return &v
}

// curves reads the asked series over a period ending now.
func (h History) curves(ids []string, period string, now, shift int64) (Answer, error) {
	level := -1
	for i, l := range levels {
		if l.Name == period {
			level = i
		}
	}
	if level < 0 {
		return Answer{}, errors.New("unknown period")
	}
	if len(ids) > maxCurves {
		return Answer{}, errors.New("at most 8 readings at a time")
	}
	l := levels[level]
	last := floorDiv(now, l.Step)
	first := last - l.Slots + 1
	a := Answer{Range: period, Start: first * l.Step, Step: l.Step, End: now, Series: []Curve{}}
	known := map[string]Listed{}
	for _, m := range h.metas(shift) {
		known[m.ID] = m
	}
	for _, id := range ids {
		m, ok := known[id]
		if !ok {
			continue
		}
		meta := m.Meta
		c := Curve{Listed: Listed{Meta: meta.shown(), Seen: m.Seen}, Min: make([]*float32, l.Slots), Avg: make([]*float32, l.Slots), Max: make([]*float32, l.Slots)}
		var sum float64
		var n int
		low, high := float32(math.Inf(1)), float32(math.Inf(-1))
		for p := first; p <= last; p++ {
			lo, avg, hi := h.point(id, level, p, shift)
			if math.IsNaN(float64(avg)) {
				continue
			}
			if meta.Gain < 0 {
				lo, hi = hi, lo
			}
			lo, avg, hi = meta.value(lo), meta.value(avg), meta.value(hi)
			if math.IsNaN(float64(lo + avg + hi)) {
				continue
			}
			i := p - first
			c.Min[i], c.Avg[i], c.Max[i] = number(lo), number(avg), number(hi)
			sum += float64(avg)
			n++
			low, high = min(low, lo), max(high, hi)
		}
		// "Now" is the last reading itself, whatever the period, and only while
		// readings are still arriving.
		if s := h.Live.Series[id]; s != nil && now-m.Seen <= 3*levels[0].Step {
			c.Now = number(meta.value(s.Last))
		}
		if n > 0 {
			c.Lowest, c.Highest, c.Mean = number(low), number(high), number(float32(sum/float64(n)))
		}
		a.Series = append(a.Series, c)
	}
	return a, nil
}
