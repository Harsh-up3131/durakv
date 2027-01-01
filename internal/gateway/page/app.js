// The page of the DuraKV demo. Everything that comes from a visitor or the
// server is shown with textContent, never as HTML.
"use strict";

const $ = (id) => document.getElementById(id);
const maxLines = 200; // kept in the console and in the log
const maxChecked = 4; // keys compared around a crash; each costs two commands of the rate limit

const typed = []; // for the arrow keys
let typedAt = 0;
let saved = []; // keys this page has set, as typed, the newest last

function element(tag, text, kind) {
  const el = document.createElement(tag);
  el.textContent = text;
  if (kind) el.className = kind;
  return el;
}
function add(list, el) {
  list.append(el);
  while (list.childElementCount > maxLines) list.firstElementChild.remove();
  list.scrollTop = list.scrollHeight;
}
const say = (text, kind) => add($("screen"), element("div", text, kind));

// log adds a row with the time: a change, or what happened to the server.
function log(text, kind) {
  const row = element("li", "", kind);
  const what = element("span", text);
  what.title = text; // long ones are cut off
  row.append(what, element("time", new Date().toLocaleTimeString("en-GB")));
  add($("log"), row);
}

function setStatus(up, text) {
  if ($("status").textContent !== text) $("status").textContent = text;
  $("status").classList.toggle("up", up);
  document.body.classList.toggle("down", !up);
}

// api returns {ok, data, retryAfter}. It never throws.
async function api(path, options) {
  try {
    const res = await fetch(path, options);
    const data = await res.json();
    return { ok: res.ok, status: res.status, data, retryAfter: Number(res.headers.get("Retry-After")) };
  } catch {
    return { ok: false, status: 0, data: { error: "Can’t reach the site. Check your connection and try again." }, retryAfter: 0 };
  }
}

// Requests run one after another. Replies then keep their order, and the first
// one can set the session cookie before the next is sent.
let queue = Promise.resolve();
function inTurn(job) {
  const result = queue.then(job);
  queue = result.catch(() => {});
  return result;
}

const send = (command) =>
  api("/api/command", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ command }),
  });

// format writes a reply the way redis-cli does.
function format({ type, value }) {
  switch (type) {
    case "value": return JSON.stringify(value);
    case "integer": return `(integer) ${value}`;
    case "null": return "(nil)";
    case "error": return `(error) ${value}`;
  }
  return value;
}

// record adds a command to the log if it changed something.
function record(line, reply) {
  // Arguments stay as typed, quotes included, so they can be sent again.
  const args = line.match(/"(?:\\.|[^"\\])*"|'[^']*'|\S+/g) ?? [];
  const name = args[0].replace(/["']/g, "").toUpperCase();
  const changed =
    (name === "SET" && reply.type === "status") ||
    ((name === "DEL" || name === "EXPIRE") && reply.type === "integer" && reply.value > 0);
  if (!changed) return;
  log([name, ...args.slice(1)].join(" "));
  if (name === "SET") saved = [...saved.filter((key) => key !== args[1]), args[1]].slice(-maxChecked);
  if (name === "DEL") saved = saved.filter((key) => !args.includes(key, 1));
}

async function run(line) {
  line = line.trim();
  if (!line) return;
  if (typed.at(-1) !== line) typed.push(line);
  typedAt = typed.length;
  if (line.toLowerCase() === "clear") {
    $("screen").replaceChildren();
    return;
  }
  await inTurn(async () => {
    say(line, "typed");
    if (line.toLowerCase() === "help") {
      say("SET key value [EX seconds] [NX | XX]\nGET key\nDEL key [key ...]\nEXISTS key [key ...]\nTTL key\nEXPIRE key seconds\nclear");
      return;
    }
    const { ok, data } = await send(line);
    if (!ok) {
      say(data.error, "error");
      return;
    }
    say(format(data), data.type === "error" ? "error" : "");
    record(line, data);
  });
}

// readSaved returns the values of the saved keys that exist, or null if one
// could not be read.
async function readSaved(keys) {
  const values = new Map();
  for (const key of keys) {
    const { ok, data } = await send(`GET ${key}`);
    if (!ok) return null;
    if (data.type === "value") values.set(key, data.value);
  }
  return values;
}

async function crash() {
  const button = $("crash");
  button.disabled = true;
  await inTurn(async () => {
    const before = await readSaved(saved);
    setStatus(false, "Killed");
    $("crash-note").textContent = "Killing the server and waiting for it to come back.";
    const { ok, status, data, retryAfter } = await api("/api/crash", { method: "POST" });
    if (!ok) {
      if (status === 429) setStatus(true, "Running");
      $("crash-note").textContent = data.error;
      coolDown(retryAfter);
      return;
    }
    const back = `Back in ${data.recovery_ms.toFixed(0)} ms`;
    log("Server killed", "kill");
    log(back, "back");
    setStatus(true, "Running");
    coolDown(60);
    $("crash-note").textContent = `${back}. Checking your keys.`;
    $("crash-note").textContent = `${back}. ${await compare(before)}`;
  });
}

// compare reads the keys again and says what became of them: each one in the
// console, and all together as the result.
async function compare(before) {
  if (saved.length === 0) return "You had nothing saved. Run a SET before the next crash.";
  const after = before && (await readSaved([...before.keys()]));
  if (!after) return "Could not check your keys this time. Wait a moment and run a GET.";
  if (before.size === 0) return "Your keys had expired before the crash. Run a SET before the next one.";
  let same = 0;
  say("Your keys after the crash", "after");
  for (const [key, value] of before) {
    if (after.get(key) === value) {
      same++;
      say(`${key} is still ${JSON.stringify(value)}`);
    } else {
      say(`${key} is different or gone. It may have expired meanwhile.`, "error");
    }
  }
  if (before.size === 1) return same ? "Your key is unchanged." : "Your key is different or gone.";
  return same === before.size ? `All ${same} keys checked are unchanged.` : `${same} of ${before.size} keys checked are unchanged.`;
}

// coolDown keeps the button off until the next crash is allowed.
function coolDown(seconds) {
  const end = Date.now() + seconds * 1000;
  const button = $("crash");
  const tick = () => {
    const left = Math.ceil((end - Date.now()) / 1000);
    if (left > 0) {
      button.textContent = `Ready in ${left} s`;
      setTimeout(tick, 250);
      return;
    }
    button.textContent = "Crash server";
    button.disabled = false;
  };
  tick();
}

const number = new Intl.NumberFormat("en");
function size(bytes) {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
  return `${(bytes / 1024 / 1024).toFixed(1)} MiB`;
}

function duration(seconds) {
  if (seconds < 60) return `${seconds} s`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)} min`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)} h`;
  return `${Math.floor(seconds / 86400)} d`;
}

async function refresh() {
  const { ok, status, data } = await api("/api/stats");
  if (!ok) {
    setStatus(false, status === 503 ? "Restarting" : "No connection");
    return;
  }
  setStatus(true, "Running");
  const reads = data.hits + data.misses;
  $("uptime").textContent = duration(data.uptime_seconds);
  $("ops").textContent = number.format(data.ops_per_second);
  $("memory").textContent = `${size(data.memory_bytes)} of ${size(data.max_memory_bytes)}`;
  $("keys").textContent = number.format(data.keys);
  $("hits").textContent = reads ? `${Math.round((100 * data.hits) / reads)}%` : "No reads yet";
}

async function poll() {
  if (!document.hidden) await refresh();
  setTimeout(poll, 2000);
}

$("prompt").addEventListener("submit", (event) => {
  event.preventDefault();
  run($("line").value);
  $("line").value = "";
});
$("line").addEventListener("keydown", (event) => {
  const step = { ArrowUp: -1, ArrowDown: 1 }[event.key];
  if (!step || typed.length === 0) return;
  event.preventDefault();
  typedAt = Math.min(Math.max(typedAt + step, 0), typed.length);
  $("line").value = typed[typedAt] ?? "";
});
document.querySelector(".examples").addEventListener("click", (event) => {
  if (event.target.matches("button")) run(event.target.textContent);
});
$("crash").addEventListener("click", crash);

// A link from the manual brings a command in the address. It is only filled in:
// a link must never be able to run something.
function fillFromAddress() {
  if (location.hash.length < 2) return;
  try {
    $("line").value = decodeURIComponent(location.hash.slice(1));
    $("line").focus();
  } catch {} // not a valid address
  history.replaceState(null, "", location.pathname);
}
addEventListener("hashchange", fillFromAddress);
fillFromAddress();

say("Type a command or pick an example below. “help” lists them all.", "hint");
poll();
