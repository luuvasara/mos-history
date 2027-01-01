// The calls the page makes. All of them are MOS's own API with the signed-in admin's token.
const pause = (ms) => new Promise((done) => setTimeout(done, ms));

export async function call(path, body, method = body === undefined ? 'GET' : 'POST', again = true, read = method === 'GET') {
  const res = await fetch(`/api/v1${path}`, {
    method,
    headers: { Authorization: `Bearer ${localStorage.getItem('authToken')}`, 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  let data;
  try {
    data = await res.json();
  } catch {
    // MOS takes 20 requests a second and then answers 429 in plain text, with nothing done: one more try.
    // Another answer without data may come after the call was carried out, so only a read is repeated.
    if (again && (res.status === 429 || read)) {
      await pause(1100);
      return call(path, body, method, false, read);
    }
    throw new Error(`MOS answered ${res.status} ${res.statusText} with a page instead of data. If that stays, sign in again.`);
  }
  if (!res.ok || data?.success === false) throw new Error(data?.error || data?.output || res.statusText);
  return data;
}

// The plugin's name, set at build time from page/plugin.config.js.
const name = __NAME__;

// Runs a command of the plugin's program and returns its JSON answer.
export async function program(...args) {
  // Only a command that changes nothing may be asked twice.
  const read = args[0] === 'list' || args[0] === 'data';
  const answer = await call('/mos/plugins/query', { command: `mos-${name}`, args, timeout: 60, parse_json: true }, 'POST', true, read);
  if (answer.timed_out) throw new Error('No answer within 60 seconds, the longest MOS waits. Try again in a minute.');
  const out = answer.output;
  if (out && typeof out === 'object') return out;
  const said = String(out || 'The program gave no answer.').trim().slice(0, 500);
  throw new Error(said.charAt(0).toUpperCase() + said.slice(1));
}
