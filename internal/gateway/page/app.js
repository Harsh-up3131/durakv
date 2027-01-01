// The page of the DuraKV demo. Everything that comes from a visitor or the
// server is shown with textContent, never as HTML.
"use strict";

const $ = (id) => document.getElementById(id);
const maxLines = 200; // kept on the screen and on the paper
const maxChecked = 4; // keys compared around a crash; each costs two commands of the rate limit

const crashNote = $("crash-note").textContent;
const typed = []; // for the arrow keys
let typedAt = 0;
let saved = []; // keys this page has set, as typed, the newest last

function add(list, text, kind, tag = "div") {
  const el = document.createElement(tag);
  el.textContent = text;
  if (kind) el.className = kind;
  list.append(el);
  while (list.childElementCount > maxLines) list.firstElementChild.remove();
  list.scrollTop = list.scrollHeight;
}
const say = (text, kind) => add($("screen"), text, kind);
const print = (text, kind) => add($("paper"), text, kind, "li");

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

// record prints a command on the paper if it changed something.
function record(line, reply) {
  // Arguments stay as typed, quotes included, so they can be sent again.
  const args = line.match(/"(?:\\.|[^"\\])*"|'[^']*'|\S+/g) ?? [];
  const name = args[0].replace(/["']/g, "").toUpperCase();
  const changed =
    (name === "SET" && reply.type === "status") ||
    ((name === "DEL" || name === "EXPIRE") && reply.type === "integer" && reply.value > 0);
  if (!changed) return;
  print([name, ...args.slice(1)].join(" "));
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
    setStatus(false, "Server killed");
    const { ok, status, data, retryAfter } = await api("/api/crash", { method: "POST" });
    if (!ok) {
      if (status === 429) setStatus(true, "Server running");
      say(data.error, "error");
      coolDown(retryAfter, data.error);
      return;
    }
    print("Server killed", "kill");
    print(`Back after ${data.recovery_ms.toFixed(0)} ms`, "back");
    setStatus(true, "Server running");
    say(`Server killed. It was back after ${data.recovery_ms.toFixed(0)} ms.`);
    say(await compare(before));
    coolDown(60, "");
  });
}

async function compare(before) {
  if (saved.length === 0) return "You had nothing saved. Run a SET before the next crash.";
  const after = before && (await readSaved([...before.keys()]));
  if (!after) return "Could not check your keys this time. Wait a moment and run a GET.";
  if (before.size === 0) return "Your keys had expired before the crash. Run a SET before the next one.";
  const same = [...before].filter(([key, value]) => after.get(key) === value);
  const lines = same.map(([key, value]) => `${key} is still ${JSON.stringify(value)}`);
  for (const key of before.keys()) {
    if (after.get(key) !== before.get(key)) lines.push(`${key} is different or gone. It may have expired meanwhile.`);
  }
  return lines.join("\n");
}

// coolDown keeps the button off until the next crash is allowed.
function coolDown(seconds, message) {
  const end = Date.now() + seconds * 1000;
  const button = $("crash");
  if (message) $("crash-note").textContent = message;
  const tick = () => {
    const left = Math.ceil((end - Date.now()) / 1000);
    if (left > 0) {
      button.textContent = `Ready in ${left} s`;
      setTimeout(tick, 250);
      return;
    }
    button.textContent = "Crash server";
    button.disabled = false;
    $("crash-note").textContent = crashNote;
  };
  tick();
}

const number = new Intl.NumberFormat("en");
function size(bytes) {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
  return `${(bytes / 1024 / 1024).toFixed(1)} MiB`;
}

async function refresh() {
  const { ok, status, data } = await api("/api/stats");
  if (!ok) {
    setStatus(false, status === 503 ? "Server restarting" : "No connection");
    return;
  }
  setStatus(true, "Server running");
  const reads = data.hits + data.misses;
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

say("Type a command or pick an example below. “help” lists them all.");
poll();
