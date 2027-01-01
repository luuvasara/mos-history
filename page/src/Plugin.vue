<!-- History: the server's readings over time, and where they are kept. -->
<template>
  <v-container class="pa-0">
    <v-alert v-if="error" type="error" variant="tonal" class="mb-4" closable @click:close="error = ''">{{ error }}</v-alert>
    <v-alert v-if="failed" type="error" variant="tonal" class="mb-4">{{ failed }}</v-alert>
    <v-alert v-if="message" type="info" variant="tonal" class="mb-4" closable @click:close="message = ''">{{ message }}</v-alert>
    <v-alert v-if="own" type="info" variant="tonal" class="mb-4">
      This MOS build draws graphs on its own Dashboard cards. This page still works, and keeps readings for up to 30 days and, with a folder, over restarts.
    </v-alert>

    <template v-if="state">
      <v-alert v-if="state.note" type="warning" variant="tonal" class="mb-4">{{ state.note }}</v-alert>
      <v-alert v-if="state.problems.length" type="warning" variant="tonal" class="mb-4">
        Not everything can be read now, so there are gaps: {{ state.problems.join('; ') }}
      </v-alert>

      <v-card class="mb-4">
        <v-card-title>Readings</v-card-title>
        <v-card-text>
          <fieldset class="periods">
            <legend>Period</legend>
            <label v-for="p in PERIODS" :key="p.id" :class="{ on: period === p.id }" :title="`One point for each ${p.step}`">
              <input v-model="period" type="radio" name="history-period" :value="p.id" @change="refresh" /> {{ p.label }}
            </label>
          </fieldset>
          <details class="pick" :open="pickOpen" @toggle="pickOpen = $event.target.open">
            <summary>Choose readings ({{ chosen.length }} of at most {{ MAX_AT_ONCE }})</summary>
            <p v-if="!state.series.length">No reading yet. The first comes within 15 seconds: <button type="button" class="link" @click="refresh">read again</button>.</p>
            <fieldset v-if="lostChosen.length" class="group">
              <legend>Not known now (untick to remove)</legend>
              <label v-for="id in lostChosen" :key="id">
                <input type="checkbox" checked @change="choose(id, false)" />
                <span>{{ id }}</span>
              </label>
            </fieldset>
            <fieldset v-for="g in groups" :key="g.id" class="group">
              <legend>{{ g.label }}</legend>
              <label v-for="s in g.series" :key="s.id">
                <input type="checkbox" :checked="chosen.includes(s.id)" :disabled="!chosen.includes(s.id) && chosen.length >= MAX_AT_ONCE" @change="choose(s.id, $event.target.checked)" />
                <span :title="sourceOf(s) ? `Sensor: ${sourceOf(s)}` : null">{{ s.name }}<span v-if="gone(s, state.now)" class="soft-text"> (not read since {{ clock(s.seen, '1h', true) }})</span></span>
              </label>
            </fieldset>
          </details>

          <ul v-if="answer?.series.length" class="legend" aria-label="How to read the graphs">
            <li><span class="key line" aria-hidden="true"></span>average of each point ({{ stepName }})</li>
            <li><span class="key band" aria-hidden="true"></span>lowest to highest within it</li>
            <li><span class="key mark" aria-hidden="true"></span>limit given by the source</li>
            <li>empty space: no reading (server off, sensor or pool gone)</li>
          </ul>
          <p v-if="!chosen.length">No reading is chosen.</p>

          <section v-for="c in answer?.series" :key="c.id" class="reading" :aria-label="c.name">
            <div class="head">
              <h3>{{ c.name }} <span class="soft-text">{{ unitOf(c) }}</span> <Help v-if="sourceOf(c)" :text="`Sensor: ${sourceOf(c)}`" /></h3>
              <button type="button" class="link" :aria-pressed="tables.includes(c.id)" @click="flip(c.id)">{{ tables.includes(c.id) ? 'Show graph' : 'Show as table' }}</button>
            </div>
            <dl class="stats">
              <div><dt>Now</dt><dd>{{ c.now === null ? 'no reading' : format(c.now, c.unit) }}</dd></div>
              <div><dt>Lowest</dt><dd>{{ format(c.lowest, c.unit) }}</dd></div>
              <div><dt>Average</dt><dd>{{ format(c.mean, c.unit) }}</dd></div>
              <div><dt>Highest</dt><dd>{{ format(c.highest, c.unit) }}</dd></div>
              <div v-if="c.total"><dt>Of</dt><dd>{{ format(c.total, c.unit) }}</dd></div>
              <div v-for="m in marksOf(c)" :key="m.label"><dt>{{ m.label }}</dt><dd>{{ format(m.value, c.unit) }}</dd></div>
            </dl>
            <div v-if="tables.includes(c.id)" class="scroll" tabindex="0" role="region" :aria-label="`${c.name} as a table`">
              <table>
                <thead><tr><th>Time</th><th>Lowest</th><th>Average</th><th>Highest</th></tr></thead>
                <tbody>
                  <tr v-for="r in rows(c, answer.start, answer.step)" :key="r.gap ? `g${r.to}` : r.time">
                    <template v-if="r.gap">
                      <td>{{ clock(r.from, answer.range, true) }} to {{ clock(r.to, answer.range, true) }}</td><td colspan="3">no reading</td>
                    </template>
                    <template v-else>
                      <td>{{ clock(r.time, answer.range, true) }}</td><td>{{ format(r.min, c.unit) }}</td><td>{{ format(r.avg, c.unit) }}</td><td>{{ format(r.max, c.unit) }}</td>
                    </template>
                  </tr>
                </tbody>
              </table>
            </div>
            <Graph v-else :curve="c" :start="answer.start" :step="answer.step" :period="answer.range" />
          </section>
        </v-card-text>
      </v-card>

      <v-card class="mb-4">
        <v-card-title>Keeping the history</v-card-title>
        <v-card-text>
          <p class="mb-2" role="status">{{ kept }}</p>
          <Field v-slot="{ note }" id="h-folder" label="Folder on a pool" note="Empty (default): memory only, lost at a restart, nothing written. Ex. /mnt/cache/history, on an SSD pool if you have one. Never the MOS stick.">
            <v-text-field id="h-folder" v-model.trim="form.folder" placeholder="ex. /mnt/cache/history" :disabled="working" variant="outlined" density="compact" hide-details :aria-describedby="note" />
          </Field>
          <Field v-slot="{ note }" id="h-int" label="Save every (minutes)" note="Default 60; 5 to 1440. A power cut loses at most this much (more while a save waits for a disk), and a restart can lose up to one interval too. Each save writes one file, at most a few MB; shorter means more writes.">
            <v-text-field id="h-int" v-model="form.interval" :disabled="working" inputmode="numeric" variant="outlined" density="compact" hide-details :aria-describedby="note" />
          </Field>
          <Field v-slot="{ note }" id="h-anyway" label="Save even if a disk sleeps" note="Off by default: a timed save waits while a disk of the folder sleeps. A disk that does not tell (many USB and SAS disks) is saved to when it is in use, at the latest after 24 hours. On: saves on time and may spin a disk up. SSDs are not affected.">
            <v-switch id="h-anyway" v-model="form.anyway" :disabled="working" color="primary" hide-details density="compact" :aria-describedby="note" />
          </Field>
          <fieldset class="group card-pick" :disabled="working">
            <legend>On the Dashboard card (at most {{ MAX_CARD }})</legend>
            <p class="small soft-text">None ticked: processor, memory, a temperature and the UPS or a pool. Add the card with the settings button of the Dashboard.</p>
            <details>
              <summary>{{ form.card.length ? `${form.card.length} chosen` : 'Default choice' }}</summary>
              <label v-for="id in lostCard" :key="id">
                <input type="checkbox" checked @change="card(id, false)" />
                <span>{{ id }} (not known now)</span>
              </label>
              <label v-for="s in state.series" :key="s.id">
                <input type="checkbox" :checked="form.card.includes(s.id)" :disabled="!form.card.includes(s.id) && form.card.length >= MAX_CARD" @change="card(s.id, $event.target.checked)" />
                <span :title="sourceOf(s) ? `Sensor: ${sourceOf(s)}` : null">{{ s.name }}</span>
              </label>
            </details>
          </fieldset>
          <div class="d-flex flex-wrap align-center ga-2 mt-3">
            <v-btn color="primary" :loading="working" :disabled="working || !edited" @click="save">Save</v-btn>
            <v-btn variant="outlined" class="soft" :disabled="working || !state.settings.folder" @click="saveNow">Save the history now</v-btn>
            <Help text="Writes the file at once, ex. before a planned restart. You asked for it, so it may wake a sleeping disk of the folder." />
          </div>
          <p class="small mt-3">
            Read every 15 seconds. 1 hour is kept at 15 s, 24 hours at 2 min, 7 days at 15 min, 30 days at 1 hour: about 57 KB of memory for each reading (this run and the saved history), at most 256 readings.
            Disk temperatures, NVMe included, are not read, as that sends a command to the drive.
            <a href="https://github.com/luuvasara/mos-history#readme" target="_blank" rel="noopener noreferrer">How it works</a>
          </p>
        </v-card-text>
      </v-card>
    </template>
    <p v-else-if="!error && !failed">Reading…</p>
  </v-container>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { program } from './api.js';
import Field from './Field.vue';
import Graph from './Graph.vue';
import Help from './Help.vue';
import { GROUPS, MAX_AT_ONCE, MAX_CARD, PERIODS, clock, encode, format, gone, marksOf, rows, sourceOf, unitOf } from './view.js';

const REMEMBER = `mos-${__NAME__}`;
const stored = (() => {
  try {
    return JSON.parse(localStorage.getItem(REMEMBER)) || {};
  } catch {
    return {};
  }
})();

const state = ref(null);
const answer = ref(null);
const error = ref('');
// Why the last reading of the page failed; gone with the next one that works.
const failed = ref('');
const message = ref('');
const own = ref(false);
const working = ref(false);
const period = ref(PERIODS.some((p) => p.id === stored.period) ? stored.period : '24h');
const chosen = ref(Array.isArray(stored.chosen) ? stored.chosen.slice(0, MAX_AT_ONCE) : []);
const pickOpen = ref(false);
const tables = ref([]);
const form = ref({ folder: '', interval: '60', anyway: false, card: [] });
let timer;
let left = false;
let asked = 0;
// Counted so that an answer asked for earlier cannot undo what came after it.
let round = 0;
let saves = 0;

const groups = computed(() => Object.entries(GROUPS)
  .map(([id, label]) => ({ id, label, series: state.value.series.filter((s) => s.group === id) })).filter((g) => g.series.length));
const stepName = computed(() => PERIODS.find((p) => p.id === answer.value?.range)?.step);
const known = computed(() => new Set(state.value?.series.map((s) => s.id)));
const lostChosen = computed(() => chosen.value.filter((id) => !known.value.has(id)));
const lostCard = computed(() => form.value.card.filter((id) => !known.value.has(id)));
const fromForm = () => ({ folder: form.value.folder || '', interval: Number(form.value.interval), anyway: form.value.anyway, card: form.value.card });
const edited = computed(() => {
  const s = state.value?.settings;
  return Boolean(s) && JSON.stringify(fromForm()) !== JSON.stringify({ folder: s.folder, interval: s.interval, anyway: s.anyway, card: s.card });
});
const kept = computed(() => {
  const s = state.value;
  if (!s.settings.folder) return 'Kept in memory only: a restart or a power cut loses it.';
  if (s.saving) {
    const latest = s.latest ? `, at the latest at ${clock(s.latest, '24h', true)}` : '';
    return `Not being saved yet: ${s.saving}${latest}. What is in memory stays there.`;
  }
  if (s.saved) return `Saved to ${s.settings.folder} at ${clock(s.saved, '1h', true)}; the next save is due ${s.settings.interval} minutes later.`;
  const loaded = s.loaded ? ` Loaded the history saved at ${clock(s.loaded, '1h', true)}.` : '';
  return `Will be saved to ${s.settings.folder} within ${s.settings.interval} minutes.${loaded}`;
});

// A browser with full storage forgets the choice; the graphs are drawn all the same.
const remember = () => {
  try {
    localStorage.setItem(REMEMBER, JSON.stringify({ period: period.value, chosen: chosen.value }));
  } catch {
    // Nothing to do.
  }
};

const draw = async () => {
  remember();
  const mine = ++asked;
  const ids = chosen.value;
  const got = await program('data', encode({ ids, range: period.value }));
  if (left || mine !== asked) return;
  got.series.sort((a, b) => ids.indexOf(a.id) - ids.indexOf(b.id));
  answer.value = got;
};

const take = (next, fill) => {
  state.value = next;
  if (fill) form.value = { folder: next.settings.folder, interval: String(next.settings.interval), anyway: next.settings.anyway, card: [...next.settings.card] };
};

const refresh = async () => {
  clearTimeout(timer);
  // Only the newest call goes on to the next one.
  const mine = ++round;
  try {
    const first = !state.value;
    const before = saves;
    const next = await program('list');
    if (left || mine !== round) return;
    // What is being typed is not overwritten.
    if (before === saves) take(next, first || !edited.value);
    if (!chosen.value.length && !stored.chosen) chosen.value = ['cpu', 'mem.used'].filter((id) => next.series.some((s) => s.id === id));
    await draw();
    if (mine === round) failed.value = '';
  } catch (e) {
    if (!left && mine === round) failed.value = `${answer.value ? 'Could not read, the graphs shown are the earlier ones' : 'Could not read'}: ${e.message}`;
  }
  if (!left && mine === round) timer = setTimeout(refresh, period.value === '1h' ? 15000 : 60000);
};

const choose = async (id, on) => {
  chosen.value = on ? [...chosen.value, id] : chosen.value.filter((c) => c !== id);
  stored.chosen = chosen.value;
  await refresh();
};
const card = (id, on) => { form.value.card = on ? [...form.value.card, id] : form.value.card.filter((c) => c !== id); };
const flip = (id) => { tables.value = tables.value.includes(id) ? tables.value.filter((t) => t !== id) : [...tables.value, id]; };

const guarded = async (work) => {
  working.value = true;
  error.value = '';
  message.value = '';
  try {
    await work();
  } catch (e) {
    error.value = e.message;
  } finally {
    working.value = false;
  }
};
const save = () => guarded(async () => {
  const minutes = String(form.value.interval).trim();
  if (!/^\d+$/.test(minutes) || Number(minutes) < 5 || Number(minutes) > 1440) {
    throw new Error('"Save every" must be a whole number of minutes from 5 to 1440.');
  }
  const next = await program('save', encode(fromForm()));
  saves += 1;
  take(next, true);
  message.value = 'Settings saved.';
});
const saveNow = () => guarded(async () => {
  const before = state.value.saved;
  const next = await program('now');
  saves += 1;
  take(next, false);
  if (next.saving) error.value = `Not saved: ${next.saving}.`;
  else if (next.saved !== before) message.value = 'The history was saved.';
});

// Our own MOS build has these graphs itself; released MOS answers 404.
const ownGraphs = async () => {
  try {
    const res = await fetch('/api/v1/system/history?range=1h', { headers: { Authorization: `Bearer ${localStorage.getItem('authToken')}` } });
    own.value = res.ok && Array.isArray((await res.json()).series);
  } catch {
    own.value = false;
  }
};

onMounted(() => { ownGraphs(); refresh(); });
onBeforeUnmount(() => { left = true; clearTimeout(timer); });
</script>

<style scoped>
:deep(.v-alert--variant-tonal .v-alert__content) { color: rgb(var(--v-theme-on-surface)); }
.small { font-size: 0.8125rem; }
.soft-text { color: color-mix(in srgb, rgb(var(--v-theme-on-surface)) 75%, transparent); font-weight: 400; }
.soft { color: color-mix(in srgb, rgb(var(--v-theme-primary)) 65%, rgb(var(--v-theme-on-surface))) !important; }
fieldset { border: 0; margin: 0; padding: 0; min-width: 0; }
legend { font-size: 0.8125rem; font-weight: 600; padding: 0; }
.periods { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 8px; }
.periods legend { margin-bottom: 4px; }
.periods label { display: inline-flex; align-items: center; gap: 6px; min-height: 32px; padding: 2px 12px; border-radius: 999px; cursor: pointer;
  border: 1px solid rgba(var(--v-theme-on-surface), 0.3); }
.periods label.on { border-color: rgb(var(--v-theme-primary)); background: color-mix(in srgb, rgb(var(--v-theme-primary)) 14%, transparent); }
input { width: 1rem; height: 1rem; accent-color: rgb(var(--v-theme-primary)); flex: none; }
summary { cursor: pointer; min-height: 32px; display: list-item; align-content: center; }
.group { margin: 8px 0; }
.group label { display: inline-flex; align-items: center; gap: 6px; min-height: 28px; margin-right: 16px; cursor: pointer; overflow-wrap: anywhere; }
.card-pick { margin-top: 12px; }
.legend { display: flex; flex-wrap: wrap; gap: 4px 16px; list-style: none; padding: 0; margin: 12px 0; font-size: 0.8125rem; }
.legend li { display: inline-flex; align-items: center; gap: 6px; }
.key { display: inline-block; width: 18px; }
.key.line { border-top: 2px solid #257de0; }
.key.band { height: 10px; background: rgba(37, 125, 224, 0.25); }
.key.mark { border-top: 2px dashed currentcolor; }
.reading { margin-top: 20px; min-width: 0; }
.head { display: flex; flex-wrap: wrap; align-items: baseline; justify-content: space-between; gap: 4px 16px; }
h3 { font-size: 1rem; font-weight: 600; overflow-wrap: anywhere; min-width: 0; }
.stats { display: flex; flex-wrap: wrap; gap: 2px 20px; margin: 4px 0 8px; font-size: 0.8125rem; }
.stats div { display: flex; gap: 6px; }
.stats dt { color: color-mix(in srgb, rgb(var(--v-theme-on-surface)) 75%, transparent); }
.stats dd { font-weight: 600; margin: 0; }
.scroll { max-height: 320px; overflow: auto; }
table { width: 100%; border-collapse: collapse; font-size: 0.8125rem; font-variant-numeric: tabular-nums; }
th, td { text-align: left; padding: 4px 8px; border-bottom: 1px solid rgba(var(--v-border-color), var(--v-border-opacity)); }
th { position: sticky; top: 0; background: rgb(var(--v-theme-background)); }
tbody tr:nth-child(even) { background: rgba(var(--v-theme-on-surface), 0.04); }
.link { font: inherit; font-size: 0.8125rem; background: none; border: 0; padding: 0; min-height: 24px; cursor: pointer; text-decoration: underline;
  color: color-mix(in srgb, rgb(var(--v-theme-primary)) 65%, rgb(var(--v-theme-on-surface))); }
a { color: color-mix(in srgb, rgb(var(--v-theme-primary)) 65%, rgb(var(--v-theme-on-surface))); }
</style>
<style>
.v-theme--dark .key.line { border-color: #338ced; }
</style>
