package main

import (
	"bytes"
	"math/rand/v2"
	"runtime"
	"testing"
)

// The most that can be held: every series filled in every ring, in memory
// twice (this run and the loaded file).
func TestLargestSizes(t *testing.T) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	const start = 1_800_000_000
	h := History{Live: newStore(), Past: newStore()}
	for _, st := range []*Store{h.Live, h.Past} {
		for i := range maxSeries {
			s := newSeries(Meta{ID: "sensor.some-isa-0000.label " + string(rune('A'+i%26)) + string(rune('A'+i/26)) + ".temp1_input", Name: "A reading", Unit: "°C"})
			s.Seen = start
			for level := range levels {
				for p := range s.Rings[level].Avg {
					v := rand.Float32() * 100
					s.Rings[level].Min[p], s.Rings[level].Avg[p], s.Rings[level].Max[p] = v-1, v, v+1
				}
			}
			st.Series[s.Meta.ID] = s
		}
		for level, l := range levels {
			st.Head[level] = start / l.Step
		}
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	var b bytes.Buffer
	if err := encode(&b, h.merged(start, 0), start); err != nil {
		t.Fatal(err)
	}
	mem := after.HeapAlloc - before.HeapAlloc
	t.Logf("%d series: %d KB in memory (this run and the loaded file), file %d KB with random numbers", maxSeries, mem>>10, b.Len()>>10)
	if mem > 20<<20 || b.Len() > maxFile/2 {
		t.Fatal("larger than stated")
	}
	if _, _, err := decode(&b); err != nil {
		t.Fatal(err)
	}
}
