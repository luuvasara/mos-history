<!-- One reading over time. The line is the average of each point, the band its
     lowest and highest reading, dashed lines the limits the source gives. A gap
     is left empty. Pointer or arrow keys read a point. -->
<template>
  <div ref="box" class="graph" :class="{ small }">
    <svg :width="width" :height="height" :viewBox="`0 0 ${width} ${height}`" tabindex="0" role="img" :aria-label="summary"
      @pointermove="point" @pointerdown="point" @pointerleave="leave" @keydown="key" @focus="focus" @blur="hovered = null">
      <template v-if="!small">
        <g v-for="t in scale.ticks" :key="t">
          <line class="grid" :x1="left" :x2="width - right" :y1="y(t)" :y2="y(t)" />
          <text class="tick" :x="left - 6" :y="y(t) + 4" text-anchor="end">{{ tickLabel(t, scale) }}</text>
        </g>
        <text v-for="t in times" :key="t.i" class="tick" :x="x(t.i)" :y="height - 4" :text-anchor="t.anchor">{{ t.label }}</text>
      </template>
      <line class="base" :x1="left" :x2="width - right" :y1="y(scale.low)" :y2="y(scale.low)" />
      <path class="band" :d="bandPath(curve.min, curve.max, x, y)" />
      <g v-for="m in marks" :key="m.label">
        <line class="mark" :x1="left" :x2="width - right" :y1="y(m.value)" :y2="y(m.value)" />
        <text v-if="!small" class="tick" :x="width - right" :y="y(m.value) - 4" text-anchor="end">{{ m.label }} {{ format(m.value, curve.unit) }}</text>
      </g>
      <path class="line" :d="linePath(curve.avg, x, y)" />
      <template v-if="hovered !== null">
        <line class="cross" :x1="x(hovered)" :x2="x(hovered)" :y1="top" :y2="height - bottom" />
        <circle v-if="curve.avg[hovered] !== null" class="dot" :cx="x(hovered)" :cy="y(curve.avg[hovered])" r="4" />
      </template>
    </svg>
    <div v-if="hovered !== null" class="tip" :style="tipPlace" aria-hidden="true">
      <div class="when">{{ clock(start + hovered * step, period, true) }}</div>
      <div v-if="curve.avg[hovered] === null">no reading</div>
      <template v-else>
        <div><strong>{{ format(curve.avg[hovered], curve.unit) }}</strong></div>
        <div v-if="curve.min[hovered] !== curve.max[hovered]" class="when">{{ format(curve.min[hovered], curve.unit) }} to {{ format(curve.max[hovered], curve.unit) }}</div>
      </template>
    </div>
    <div class="sr" aria-live="polite">{{ said }}</div>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { axis, bandPath, clock, format, linePath, marksOf, tickLabel } from './view.js';

const props = defineProps({
  curve: { type: Object, required: true }, start: { type: Number, required: true }, step: { type: Number, required: true },
  period: { type: String, required: true }, small: { type: Boolean, default: false },
});

const box = ref(null);
const width = ref(300);
const hovered = ref(null);
const byKey = ref(false);
// Another period has other points, often fewer.
watch(() => props.period, () => { hovered.value = null; });
let watcher;
onMounted(() => {
  watcher = new ResizeObserver(([e]) => { width.value = Math.max(120, Math.floor(e.contentRect.width)); });
  watcher.observe(box.value);
});
onBeforeUnmount(() => watcher?.disconnect());

const height = computed(() => (props.small ? 48 : 180));
const left = computed(() => (props.small ? 2 : 52));
const right = computed(() => (props.small ? 6 : 10));
const top = computed(() => (props.small ? 6 : 14));
const bottom = computed(() => (props.small ? 4 : 20));
const count = computed(() => props.curve.avg.length);
const scale = computed(() => axis(props.curve));
const marks = computed(() => marksOf(props.curve).filter((m) => m.value >= scale.value.low && m.value <= scale.value.high));
const x = (i) => left.value + (i / Math.max(1, count.value - 1)) * (width.value - left.value - right.value);
const y = (v) => height.value - bottom.value - ((v - scale.value.low) / (scale.value.high - scale.value.low)) * (height.value - top.value - bottom.value);
const times = computed(() => {
  const n = width.value < 500 ? 3 : 5;
  return Array.from({ length: n }, (_, k) => {
    const i = Math.round((k / (n - 1)) * (count.value - 1));
    return { i, label: clock(props.start + i * props.step, props.period), anchor: k === 0 ? 'start' : k === n - 1 ? 'end' : 'middle' };
  });
});

const describe = (i) => {
  const c = props.curve;
  const when = clock(props.start + i * props.step, props.period, true);
  return c.avg[i] === null ? `${when}: no reading` : `${when}: ${format(c.avg[i], c.unit)}, from ${format(c.min[i], c.unit)} to ${format(c.max[i], c.unit)}`;
};
const said = computed(() => (byKey.value && hovered.value !== null ? describe(hovered.value) : ''));
const summary = computed(() => {
  const c = props.curve;
  const stats = c.mean === null ? 'no reading in this period' : `lowest ${format(c.lowest, c.unit)}, average ${format(c.mean, c.unit)}, highest ${format(c.highest, c.unit)}`;
  return `${c.name}: ${stats}. Left and right arrow keys read the points.`;
});

const lastRead = () => {
  for (let i = count.value - 1; i >= 0; i -= 1) if (props.curve.avg[i] !== null) return i;
  return count.value - 1;
};
const point = (event) => {
  const from = event.currentTarget.getBoundingClientRect().left;
  const share = (event.clientX - from - left.value) / (width.value - left.value - right.value);
  byKey.value = false;
  hovered.value = Math.max(0, Math.min(count.value - 1, Math.round(share * (count.value - 1))));
};
// A finger lifted leaves what it read on the screen until something else is touched.
const leave = (event) => { if (event.pointerType !== 'touch') hovered.value = null; };
const focus = (event) => {
  if (!event.target.matches(':focus-visible')) return;
  byKey.value = true;
  hovered.value = lastRead();
};
const key = (event) => {
  const jump = { ArrowLeft: -1, ArrowRight: 1, PageUp: -12, PageDown: 12 }[event.key];
  let to = hovered.value ?? lastRead();
  if (jump) to += jump;
  else if (event.key === 'Home') to = 0;
  else if (event.key === 'End') to = count.value - 1;
  else if (event.key === 'Escape') { hovered.value = null; return; } else return;
  event.preventDefault();
  byKey.value = true;
  hovered.value = Math.max(0, Math.min(count.value - 1, to));
};
const tipPlace = computed(() => {
  const at = x(hovered.value);
  return at > width.value / 2 ? { right: `${width.value - at + 8}px` } : { left: `${at + 8}px` };
});
</script>

<style scoped>
.graph { position: relative; width: 100%; min-width: 0; --series: #257de0; }
svg { display: block; touch-action: pan-y; }
svg:focus-visible { outline: 2px solid rgb(var(--v-theme-primary)); outline-offset: 2px; }
.grid { stroke: rgba(var(--v-theme-on-surface), 0.09); stroke-width: 1; }
.base { stroke: rgba(var(--v-theme-on-surface), 0.3); stroke-width: 1; }
.tick { fill: color-mix(in srgb, rgb(var(--v-theme-on-surface)) 72%, transparent); font-size: 11px; font-variant-numeric: tabular-nums; }
.line { fill: none; stroke: var(--series); stroke-width: 2; stroke-linejoin: round; stroke-linecap: round; }
.band { fill: var(--series); fill-opacity: 0.18; stroke: none; }
.mark { stroke: color-mix(in srgb, rgb(var(--v-theme-on-surface)) 65%, transparent); stroke-width: 1.5; stroke-dasharray: 6 4; }
.cross { stroke: rgba(var(--v-theme-on-surface), 0.45); stroke-width: 1; }
.dot { fill: var(--series); stroke: rgb(var(--v-theme-background)); stroke-width: 2; }
.tip { position: absolute; top: 4px; pointer-events: none; z-index: 2; padding: 4px 8px; border-radius: 6px; font-size: 0.75rem; line-height: 1.4; white-space: nowrap;
  background: rgb(var(--v-theme-surface)); color: rgb(var(--v-theme-on-surface)); border: 1px solid rgba(var(--v-theme-on-surface), 0.25); }
.when { opacity: 0.8; }
.sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
</style>
<style>
.v-theme--dark .graph { --series: #338ced; }
</style>
