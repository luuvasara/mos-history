<!-- The Dashboard card: a few readings as small graphs. MOS gives a card no
     settings, so what it shows is chosen on the plugin's page. -->
<template>
  <div class="card-body">
    <p v-if="error" class="text-body-2" role="alert">{{ error }}</p>
    <p v-else-if="!answer" class="text-body-2">Reading…</p>
    <p v-else-if="!answer.series.length" class="text-body-2">No reading yet. The first comes within 15 seconds.</p>
    <ul v-else>
      <li v-for="c in answer.series" :key="c.id">
        <div class="head">
          <span class="name">{{ c.name }}</span>
          <span class="now">{{ c.now === null ? 'no reading now' : format(c.now, c.unit) }}</span>
          <Help :text="tip(c)" />
        </div>
        <Graph :curve="c" :start="answer.start" :step="answer.step" period="1h" small />
      </li>
    </ul>
    <p class="foot"><router-link :to="`/plugins/${plugin}`">All readings and periods</router-link> · last hour</p>
  </div>
</template>

<script setup>
import { onBeforeUnmount, onMounted, ref } from 'vue';
import { program } from './api.js';
import Graph from './Graph.vue';
import Help from './Help.vue';
import { cardChoice, encode, format, sourceOf } from './view.js';

const plugin = __NAME__;
const answer = ref(null);
const error = ref('');
let timer;
let left = false;

const tip = (c) => {
  const source = sourceOf(c) ? ` Sensor: ${sourceOf(c)}.` : '';
  if (c.mean === null) return `No reading in the last hour.${source}`;
  return `Last hour: lowest ${format(c.lowest, c.unit)}, average ${format(c.mean, c.unit)}, highest ${format(c.highest, c.unit)}. Point at the graph, or use the arrow keys on it, to read a moment.${source}`;
};

const read = async () => {
  try {
    const state = await program('list');
    const ids = cardChoice(state.settings.card, state.series);
    const got = await program('data', encode({ ids, range: '1h' }));
    // In the order chosen, not the order of the answer.
    got.series.sort((a, b) => ids.indexOf(a.id) - ids.indexOf(b.id));
    if (!left) { answer.value = got; error.value = ''; }
  } catch (e) {
    if (!left) error.value = `History cannot be read: ${e.message}`;
  }
  if (!left) timer = setTimeout(read, 30000);
};
onMounted(read);
onBeforeUnmount(() => { left = true; clearTimeout(timer); });
</script>

<style scoped>
.card-body { padding: 8px 16px 12px; }
ul { list-style: none; margin: 0; padding: 0; display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 14rem), 1fr)); gap: 12px 16px; }
li { min-width: 0; }
.head { display: flex; align-items: center; gap: 6px; font-size: 0.8125rem; }
.name { min-width: 0; flex: 1; overflow-wrap: anywhere; }
.now { font-weight: 600; white-space: nowrap; }
.foot { margin: 8px 0 0; font-size: 0.8125rem; }
a { color: color-mix(in srgb, rgb(var(--v-theme-primary)) 65%, rgb(var(--v-theme-on-surface))); }
</style>
