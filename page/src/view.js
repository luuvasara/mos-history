// The page's own logic: units, the shape of a line with gaps, ticks, names.

export const PERIODS = [
  { id: '1h', label: '1 hour', step: '15 seconds' },
  { id: '24h', label: '24 hours', step: '2 minutes' },
  { id: '7d', label: '7 days', step: '15 minutes' },
  { id: '30d', label: '30 days', step: '1 hour' },
];

export const GROUPS = {
  processor: 'Processor', memory: 'Memory', network: 'Network', temperature: 'Temperatures',
  voltage: 'Voltages', fan: 'Fans', power: 'Power', ups: 'UPS', pool: 'Pools', other: 'Other',
};

export const MAX_AT_ONCE = 8;
export const MAX_CARD = 4;

export const encode = (value) => btoa(String.fromCharCode(...new TextEncoder().encode(JSON.stringify(value))))
  .replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');

const STEPS = ['', 'K', 'M', 'G', 'T', 'P'];
const short = (v) => {
  const a = Math.abs(v);
  const digits = a >= 100 || a === 0 ? 0 : a >= 10 ? 1 : 2;
  return String(Number(v.toFixed(digits)));
};

// How large one unit of an axis is: bytes step by 1024, runtime by minutes or hours.
export function scaleOf(unit, top) {
  if (unit === 'B' || unit === 'B/s') {
    let i = 0;
    while (top / 1024 ** i >= 1000 && i < STEPS.length - 1) i += 1;
    return { by: 1024 ** i, unit: `${STEPS[i]}${i ? 'iB' : 'B'}${unit === 'B/s' ? '/s' : ''}` };
  }
  if (unit === 's') return top >= 7200 ? { by: 3600, unit: 'h' } : { by: 60, unit: 'min' };
  return { by: 1, unit };
}

export function format(value, unit) {
  if (value === null || value === undefined) return 'no reading';
  const s = scaleOf(unit, Math.abs(value));
  return `${short(value / s.by)}${s.unit === '%' ? '' : ' '}${s.unit}`.trim();
}

const nice = (span) => {
  const base = 10 ** Math.floor(Math.log10(span));
  return [1, 2, 2.5, 5, 10].map((m) => m * base).find((v) => v >= span);
};

// The value axis. Percentages and amounts of a whole start at 0; a voltage or a
// temperature is shown around what it did, so that a change can be seen.
export function axis(curve) {
  const seen = [...curve.min, ...curve.max].filter((v) => v !== null);
  const marks = [curve.low, curve.high, curve.crit].filter((v) => v !== undefined && v !== null);
  if (!seen.length) return { low: 0, high: 1, ticks: [0, 1], by: 1, unit: curve.unit };
  let top = Math.max(...seen);
  let bottom = Math.min(...seen);
  // A mark near the readings is drawn; one far away would flatten the line.
  const reach = Math.max(top - bottom, Math.abs(top) * 0.5, 1);
  for (const m of marks) if (m <= top + reach && m >= bottom - reach) { top = Math.max(top, m); bottom = Math.min(bottom, m); }
  const zero = ['%', 'B', 'B/s', 's', 'RPM', 'W', 'A', ''].includes(curve.unit);
  if (zero) bottom = Math.min(0, bottom);
  if (curve.unit === '%' && top <= 100) top = 100;
  const scale = scaleOf(curve.unit, Math.max(Math.abs(top), Math.abs(bottom)));
  let low = bottom / scale.by;
  let high = top / scale.by;
  if (high - low < 1e-9) { high += 1; low -= zero ? 0 : 1; }
  const step = nice((high - low) / 4);
  low = Math.floor(low / step) * step;
  high = Math.ceil(high / step) * step;
  const ticks = [];
  for (let v = low; v <= high + step / 2; v += step) ticks.push(Number(v.toPrecision(10)));
  return { low: low * scale.by, high: high * scale.by, ticks: ticks.map((v) => v * scale.by), by: scale.by, unit: scale.unit };
}

export const tickLabel = (v, a) => String(Number((v / a.by).toPrecision(6)));

// The stretches of points that have a reading: a gap is never bridged.
export function runs(values) {
  const out = [];
  let open = null;
  values.forEach((v, i) => {
    if (v === null) { open = null; return; }
    if (!open) { open = []; out.push(open); }
    open.push(i);
  });
  return out;
}

const at = (n) => Math.round(n * 10) / 10;

export function linePath(values, x, y) {
  return runs(values).map((r) => (r.length === 1
    ? `M${at(x(r[0]) - 1)} ${at(y(values[r[0]]))}h2`
    : r.map((i, n) => `${n ? 'L' : 'M'}${at(x(i))} ${at(y(values[i]))}`).join(''))).join('');
}

// The area between the lowest and the highest reading of each point.
export function bandPath(min, max, x, y) {
  return runs(min).filter((r) => r.length > 1).map((r) => `M${r.map((i) => `${at(x(i))} ${at(y(max[i]))}`).join('L')}L${[...r].reverse().map((i) => `${at(x(i))} ${at(y(min[i]))}`).join('L')}Z`).join('');
}

export function clock(seconds, period, long = false) {
  const d = new Date(seconds * 1000);
  const time = d.toLocaleTimeString('en-GB', period === '1h' && long ? { hour: '2-digit', minute: '2-digit', second: '2-digit' } : { hour: '2-digit', minute: '2-digit' });
  const day = d.toLocaleDateString('en-GB', { day: 'numeric', month: 'short' });
  if (long) return `${day} ${time}`;
  return period === '7d' || period === '30d' ? day : time;
}

// Rows of the table: every point with a reading, newest first, a gap as one row.
export function rows(curve, start, step) {
  const out = [];
  let gap = null;
  for (let i = curve.avg.length - 1; i >= 0; i -= 1) {
    const time = start + i * step;
    if (curve.avg[i] === null) {
      if (!gap) { gap = { gap: true, from: time, to: time }; out.push(gap); }
      gap.from = time;
      continue;
    }
    gap = null;
    out.push({ time, min: curve.min[i], avg: curve.avg[i], max: curve.max[i] });
  }
  return out;
}

// The source of a sensor reading as the kernel and `sensors` name it, or ''.
export const sourceOf = (series) => (series.id.startsWith('sensor.') ? series.id.slice(7).replace(/\.percent$/, '') : '');

export const gone = (series, now) => now - series.seen > 60;

// What the dashboard card shows when nothing was chosen.
export function cardChoice(chosen, series) {
  const have = new Set(series.map((s) => s.id));
  const own = chosen.filter((id) => have.has(id)).slice(0, MAX_CARD);
  if (chosen.length) return own;
  const first = (test) => series.find(test)?.id;
  return [first((s) => s.id === 'cpu'), first((s) => s.id === 'mem.used'), first((s) => s.name?.startsWith('Processor temperature')) || first((s) => s.group === 'temperature'), first((s) => s.id === 'ups.load') || first((s) => s.group === 'pool')].filter(Boolean);
}

export function marksOf(curve) {
  return [['Lower limit', curve.low], ['Upper limit', curve.high], ['Critical', curve.crit]]
    .filter(([, v]) => v !== undefined && v !== null).map(([label, value]) => ({ label, value }));
}

// The heading's unit is the graph's own, which a limit far above the readings can raise.
export function unitOf(curve) {
  const u = axis(curve).unit;
  return u ? `(${u})` : '';
}
