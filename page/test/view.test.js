import assert from 'node:assert/strict';
import fs from 'node:fs';
import test from 'node:test';
import config from '../plugin.config.js';
import { axis, bandPath, cardChoice, encode, format, linePath, marksOf, rows, runs, sourceOf, tickLabel, unitOf } from '../src/view.js';

const root = new URL('../../', import.meta.url);
const curve = (avg, more = {}) => ({ unit: '%', min: avg, avg, max: avg, ...more });
const x = (i) => i * 10;
const y = (v) => 100 - v;

test('the name is the one of name.sh, and MOS is offered a card', () => {
  assert.equal(config.name, fs.readFileSync(new URL('name.sh', root), 'utf8').match(/^NAME=(.+)$/m)[1]);
  assert.equal(config.widget, true);
  assert.match(config.version, /^\d{4}\.\d{3,4}\.\d+$/);
});

test('a gap is never bridged and never drawn as zero', () => {
  const v = [1, 2, null, null, 5, null, 7, 8];
  assert.deepEqual(runs(v), [[0, 1], [4], [6, 7]]);
  assert.equal(linePath(v, x, y), 'M0 99L10 98M39 95h2M60 93L70 92');
  assert.equal(bandPath(v, v, x, y).match(/M/g).length, 2);
  assert.equal(linePath([null, null], x, y), '');
});

test('units', () => {
  assert.equal(format(null, '%'), 'no reading');
  assert.equal(format(12.345, '%'), '12.3%');
  assert.equal(format(0, 'B/s'), '0 B/s');
  assert.equal(format(3 * 1024 ** 3, 'B'), '3 GiB');
  assert.equal(format(1500, 'B/s'), '1.46 KiB/s');
  assert.equal(format(90, 's'), '1.5 min');
  assert.equal(format(10800, 's'), '3 h');
  assert.equal(format(231.4, 'V'), '231 V');
  assert.equal(format(1.5, ''), '1.5');
});

test('the axis: from zero for amounts, around the readings for a voltage', () => {
  assert.deepEqual(axis(curve([3, 40])).ticks, [0, 25, 50, 75, 100]);
  const v = axis(curve([11.9, 12.1], { unit: 'V' }));
  assert.ok(v.low > 0 && v.low <= 11.9 && v.high >= 12.1);
  const t = axis(curve([40, 45], { unit: '°C', high: 50, crit: 500 }));
  assert.ok(t.high >= 50 && t.high < 100, 'a near limit is inside, a far one does not flatten the line');
  const bytes = axis(curve([0, 5 * 1024 ** 3], { unit: 'B' }));
  assert.equal(bytes.unit, 'GiB');
  assert.equal(tickLabel(bytes.ticks[1], bytes), '2');
  assert.ok(axis(curve([null])).ticks.length);
  const flat = axis(curve([0, 0], { unit: 'B/s' }));
  assert.ok(flat.high > flat.low);
});

test('the table has each gap as one row', () => {
  const c = curve([1, null, null, 4]);
  assert.deepEqual(rows(c, 100, 10), [{ time: 130, min: 4, avg: 4, max: 4 }, { gap: true, from: 110, to: 120 }, { time: 100, min: 1, avg: 1, max: 1 }]);
});

test('the card: the chosen readings that exist, else a default', () => {
  const series = [{ id: 'cpu' }, { id: 'mem.used' }, { id: 'sensor.a', group: 'temperature' }, { id: 'pool.x', group: 'pool' }];
  assert.deepEqual(cardChoice([], series), ['cpu', 'mem.used', 'sensor.a', 'pool.x']);
  assert.deepEqual(cardChoice(['gone', 'sensor.a'], series), ['sensor.a']);
});

test('marks only where the source gives them; arguments carry no forbidden signs', () => {
  assert.deepEqual(marksOf({ low: 1 }).map((m) => m.label), ['Lower limit']);
  assert.match(encode({ ids: ['sensor.x-isa-0.+12V (a).in1_input'], range: '1h' }), /^[A-Za-z0-9_-]+$/);
});

test('links that leave the page open a new tab', () => {
  for (const f of ['Plugin.vue', 'Widget.vue', 'Graph.vue']) {
    const text = fs.readFileSync(new URL(`page/src/${f}`, root), 'utf8');
    for (const a of text.match(/<a [^>]*href="https?:[^>]*>/g) || []) assert.match(a, /target="_blank" rel="noopener noreferrer"/);
  }
});

test('the source of a sensor, and the processor temperature on the card by default', () => {
  assert.equal(sourceOf({ id: 'sensor.nct6775-isa-0290.fan1.fan1_input.percent' }), 'nct6775-isa-0290.fan1.fan1_input');
  assert.equal(sourceOf({ id: 'cpu' }), '');
  const series = [{ id: 'a', group: 'temperature', name: 'NVMe nvme0 temperature' }, { id: 'b', group: 'temperature', name: 'Processor temperature' }];
  assert.deepEqual(cardChoice([], series), ['b']);
});

test('the heading has the unit of the axis, also when a limit raises it', () => {
  const G = 1024 ** 3;
  const c = { unit: 'B', min: [895 * G, 900 * G], avg: [896 * G, 901 * G], max: [897 * G, 902 * G], high: 1100 * G, total: 1375 * G };
  assert.equal(axis(c).unit, 'TiB');
  assert.equal(unitOf(c), '(TiB)');
});
