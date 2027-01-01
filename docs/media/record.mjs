// Records demo.mp4 and demo.gif from the real page. Needs Chrome, ffmpeg and
// Node 22 or later:
//
//	go build -o bin/ ./cmd/... && node docs/media/record.mjs
import { spawn, execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

const chrome = process.env.CHROME ?? "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
const out = import.meta.dirname;
const dir = mkdtempSync(join(tmpdir(), "durakv-record-"));
const [web, db, debug] = [18191, 18192, 18193];
const children = [
  spawn("bin/durakv-gateway", ["--addr", `127.0.0.1:${web}`, "--db", `127.0.0.1:${db}`, "--dir", join(dir, "data")]),
  spawn(chrome, ["--headless=new", `--remote-debugging-port=${debug}`, `--user-data-dir=${join(dir, "profile")}`, "--no-first-run", "--hide-scrollbars", "about:blank"]),
];

async function until(check) {
  for (const end = Date.now() + 15_000; Date.now() < end; await sleep(50)) if (await check()) return;
  throw new Error(`timeout: ${check}`);
}

try {
  const answers = (url) => fetch(url).then((r) => r.ok, () => false);
  await until(() => answers(`http://127.0.0.1:${web}/health`));
  await until(() => answers(`http://127.0.0.1:${debug}/json/version`));
  const tab = await (await fetch(`http://127.0.0.1:${debug}/json/new?about:blank`, { method: "PUT" })).json();
  const ws = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((open) => (ws.onopen = open));
  const waiting = new Map();
  let id = 0;
  ws.onmessage = ({ data }) => { const m = JSON.parse(data); waiting.get(m.id)?.(m); };
  const call = (method, params = {}) => new Promise((done, fail) => {
    waiting.set(++id, (m) => (m.error ? fail(new Error(m.error.message)) : done(m.result)));
    ws.send(JSON.stringify({ id, method, params }));
  });
  const run = async (f, ...args) => {
    const r = await call("Runtime.evaluate", { expression: `(${f})(...${JSON.stringify(args)})`, returnByValue: true, awaitPromise: true });
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description);
    return r.result.value;
  };

  await call("Emulation.setDeviceMetricsOverride", { width: 1280, height: 744, deviceScaleFactor: 1.5, mobile: false });
  await call("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] });
  await call("Page.navigate", { url: `http://127.0.0.1:${web}/` });
  await until(() => run(() => document.getElementById("status")?.textContent === "Running"));
  await run(() => {
    const make = (styles) => { const e = document.createElement("div"); Object.assign(e.style, styles); document.documentElement.append(e); return e; };
    window.caption = make({ position: "fixed", inset: "0 0 auto 0", height: "56px", display: "grid", placeItems: "center", background: "#1b2130", color: "#fff", font: '600 22px "Hanken Grotesk"', zIndex: 9 });
    window.pointer = make({ pointerEvents: "none", position: "fixed", left: "640px", top: "500px", width: "22px", height: "22px", margin: "-11px", borderRadius: "50%", border: "2px solid #fff", background: "rgba(27,33,48,.55)", transition: "left .6s, top .6s, transform .12s", zIndex: 10 });
  });

  // Takes pictures as fast as Chrome gives them, each with its real time.
  const frames = [];
  let recording = true;
  let paused = false; // Chrome can lose a click while it takes a picture
  let picture = Promise.resolve();
  const camera = (async () => {
    while (recording) {
      const at = Date.now();
      if (paused) { await sleep(5); continue; }
      picture = call("Page.captureScreenshot", { format: "jpeg", quality: 95 });
      const { data } = await picture;
      const file = join(dir, `${String(frames.length).padStart(5, "0")}.jpg`);
      writeFileSync(file, Buffer.from(data, "base64"));
      frames.push({ at, file });
      await sleep(Math.max(0, 50 - (Date.now() - at)));
    }
  })();

  const say = (text) => run((t) => { caption.textContent = t; }, text);
  const type = async (line) => {
    await run(() => document.getElementById("line").focus());
    for (const c of line) { await call("Input.insertText", { text: c }); await sleep(55); }
    await sleep(350);
    await call("Input.dispatchKeyEvent", { type: "keyDown", key: "Enter", windowsVirtualKeyCode: 13, text: "\r" });
    await call("Input.dispatchKeyEvent", { type: "keyUp", key: "Enter", windowsVirtualKeyCode: 13 });
  };
  const click = async (selector) => {
    const [x, y] = await run((s) => {
      const r = document.querySelector(s).getBoundingClientRect();
      const at = [r.x + r.width / 2, r.y + r.height / 2];
      pointer.style.left = `${at[0]}px`; pointer.style.top = `${at[1]}px`;
      return at;
    }, selector);
    await sleep(1100);
    await run(() => { pointer.style.transform = "scale(.7)"; });
    paused = true;
    await picture;
    for (const t of ["mousePressed", "mouseReleased"]) await call("Input.dispatchMouseEvent", { type: t, x, y, button: "left", clickCount: 1 });
    paused = false;
    await sleep(150);
    await run(() => { pointer.style.transform = ""; });
  };

  await say("DuraKV: a small Redis, built from scratch in Go");
  await sleep(3000);
  await run(() => scrollTo({ top: 176, behavior: "smooth" }));
  await sleep(900);
  await say("Every change goes to a log on disk before you get the reply");
  await type("SET city Tokyo");
  await sleep(1200);
  await type('SET greeting "Hello world"');
  await sleep(1800);
  await say("Keys can expire");
  await type("SET code 1234 EX 60");
  await sleep(900);
  await type("TTL code");
  await sleep(1800);
  const gifStart = Date.now();
  await say("Now kill the real server process, with no warning");
  await sleep(900);
  await click("#crash");
  await until(() => run(() => document.getElementById("crash-note").textContent.includes("unchanged")));
  await say("It reads the log, and the data is back");
  await run(() => { pointer.style.left = "1000px"; pointer.style.top = "400px"; });
  await sleep(3200);
  await type("GET city");
  await sleep(2200);
  const gifEnd = Date.now();
  await say("Try it yourself: durakv.onrender.com");
  await sleep(3500);
  recording = false;
  await camera;

  const list = (from, to) => {
    const part = frames.filter((f) => f.at >= from && f.at <= to);
    const file = join(dir, `list-${from}.txt`);
    writeFileSync(file, part.map((f, i) => `file '${f.file}'\nduration ${((part[i + 1]?.at ?? f.at + 50) - f.at) / 1000}`).join("\n"));
    return file;
  };
  const ffmpeg = (from, to, ...args) => execFileSync("ffmpeg", ["-v", "error", "-y", "-f", "concat", "-safe", "0", "-i", list(from, to), ...args]);
  mkdirSync(out, { recursive: true });
  ffmpeg(0, Infinity, "-vf", "fps=30,format=yuv420p", "-c:v", "libx264", "-crf", "20", "-preset", "slow", "-movflags", "+faststart", join(out, "demo.mp4"));
  ffmpeg(gifStart, gifEnd, "-vf", "fps=12,scale=960:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=256:stats_mode=full[p];[b][p]paletteuse=dither=none:diff_mode=rectangle", join(out, "demo.gif"));
  console.log(`${frames.length} frames in ${((frames.at(-1).at - frames[0].at) / 1000).toFixed(1)} s`);
} finally {
  const gone = children.map((c) => new Promise((done) => c.on("exit", done)));
  for (const c of children) c.kill();
  await Promise.all(gone);
  rmSync(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
}
