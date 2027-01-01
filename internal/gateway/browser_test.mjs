// Tests the page in a real Chrome, against the real gateway and DuraKV.
// It needs Node 22 or later, and no packages:
//
//	go build -o bin/ ./cmd/... && node internal/gateway/browser_test.mjs bin
//
// CHROME sets the browser. SHOTS saves screenshots to a folder.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

const bin = resolve(process.argv[2] ?? "bin");
const chrome = process.env.CHROME ??
  (process.platform === "darwin" ? "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" : "google-chrome");
const dir = mkdtempSync(join(tmpdir(), "durakv-browser-"));

const freePort = () => new Promise((done) => {
  const s = createServer().listen(0, "127.0.0.1", () => {
    const { port } = s.address();
    s.close(() => done(port));
  });
});

async function until(what, check) {
  for (const end = Date.now() + 15_000; Date.now() < end; await sleep(50)) {
    const result = await check();
    if (result) return result;
  }
  throw new Error(`timeout: ${what}`);
}

// Page controls one tab through the Chrome DevTools protocol.
class Page {
  static async open(debugPort, url) {
    const res = await fetch(`http://127.0.0.1:${debugPort}/json/new?about:blank`, { method: "PUT" });
    const page = new Page();
    page.problems = [];
    page.waiting = new Map();
    page.id = 0;
    page.ws = new WebSocket((await res.json()).webSocketDebuggerUrl);
    await new Promise((open) => (page.ws.onopen = open));
    page.ws.onmessage = ({ data }) => {
      const m = JSON.parse(data);
      if (m.id) page.waiting.get(m.id)(m);
      if (m.method === "Runtime.exceptionThrown") page.problems.push(m.params.exceptionDetails.exception?.description);
      // Refused requests (4xx, 5xx) are expected and logged by "network".
      if (m.method === "Log.entryAdded" && m.params.entry.source !== "network") page.problems.push(m.params.entry.text);
    };
    await page.call("Runtime.enable");
    await page.call("Log.enable");
    await page.call("Page.enable");
    await page.call("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] });
    await page.size(1280, 900);
    await page.call("Page.navigate", { url });
    await until("page is connected", () => page.eval(`document.getElementById("status")?.textContent === "Running"`));
    return page;
  }
  call(method, params = {}) {
    return new Promise((done, fail) => {
      this.waiting.set(++this.id, (m) => (m.error ? fail(new Error(`${method}: ${m.error.message}`)) : done(m.result)));
      this.ws.send(JSON.stringify({ id: this.id, method, params }));
    });
  }
  async eval(expression) {
    const { result, exceptionDetails } = await this.call("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
    if (exceptionDetails) throw new Error(exceptionDetails.exception?.description ?? exceptionDetails.text);
    return result.value;
  }
  size(width, height) {
    return this.call("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 1, mobile: width < 600 });
  }
  text(id) { return this.eval(`document.getElementById("${id}").innerText`); }
  async key(key, code, text) {
    await this.call("Input.dispatchKeyEvent", { type: "keyDown", key, windowsVirtualKeyCode: code, text });
    await this.call("Input.dispatchKeyEvent", { type: "keyUp", key, windowsVirtualKeyCode: code });
  }
  // run types a command and returns the lines that appear after it.
  async run(line) {
    const count = () => this.eval(`document.getElementById("screen").childElementCount`);
    const before = await count();
    await this.eval(`document.getElementById("line").focus()`);
    await this.call("Input.insertText", { text: line });
    await this.key("Enter", 13, "\r");
    await until(`reply to ${line}`, async () => (await count()) >= before + 2);
    return this.eval(`[...document.getElementById("screen").children].slice(${before + 1}).map((e) => e.textContent).join("\\n")`);
  }
  async click(selector) {
    const { x, y } = await this.eval(`(() => { const e = document.querySelector(${JSON.stringify(selector)}); e.scrollIntoView({block: "center"});
      const r = e.getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
    for (const type of ["mousePressed", "mouseReleased"]) {
      await this.call("Input.dispatchMouseEvent", { type, x, y, button: "left", clickCount: 1 });
    }
  }
  async shot(name) {
    if (!process.env.SHOTS) return;
    await this.eval(`scrollTo(0, 0)`);
    await sleep(300); // the last animation
    const { data } = await this.call("Page.captureScreenshot", { captureBeyondViewport: true, format: "png" });
    writeFileSync(join(process.env.SHOTS, `${name}.png`), Buffer.from(data, "base64"));
  }
}

// lowContrast runs in the page. It returns texts with a contrast below 4.5:1.
function lowContrast() {
  const canvas = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
  const rgba = (color) => {
    canvas.clearRect(0, 0, 1, 1);
    canvas.fillStyle = color;
    canvas.fillRect(0, 0, 1, 1);
    return [...canvas.getImageData(0, 0, 1, 1).data];
  };
  const light = (color) => {
    const [r, g, b] = rgba(color).map((c) => (c /= 255) <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const found = [];
  for (const el of document.querySelectorAll("body *")) {
    const text = [...el.childNodes].filter((n) => n.nodeType === 3).map((n) => n.data.trim()).join("");
    if (!text || !el.checkVisibility()) continue;
    let behind = el;
    while (behind.parentElement && rgba(getComputedStyle(behind).backgroundColor)[3] < 255) behind = behind.parentElement;
    const [a, b] = [light(getComputedStyle(el).color), light(getComputedStyle(behind).backgroundColor)];
    const contrast = (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
    if (contrast < 4.5) found.push(`${contrast.toFixed(2)} ${text}`);
  }
  return found;
}

const children = [];
function start(program, args) {
  const child = spawn(program, args, { stdio: ["ignore", "ignore", "pipe"] });
  child.output = "";
  child.stderr.on("data", (d) => (child.output += d));
  child.gone = new Promise((done) => child.on("exit", done).on("error", done));
  children.push(child);
  return child;
}

try {
  const [web, db, debug] = [await freePort(), await freePort(), await freePort()];
  const url = `http://127.0.0.1:${web}/`;
  const gateway = start(join(bin, "durakv-gateway"), ["--addr", `127.0.0.1:${web}`, "--db", `127.0.0.1:${db}`, "--dir", join(dir, "data")]);
  start(chrome, ["--headless=new", `--remote-debugging-port=${debug}`, `--user-data-dir=${join(dir, "profile")}`, "--no-first-run", "--disable-background-networking", ...(process.env.CI ? ["--no-sandbox"] : []), "about:blank"]);
  const answers = (u) => fetch(u).then((r) => r.ok, () => false);
  await until(`gateway: ${gateway.output}`, () => answers(`${url}health`));
  await until("Chrome", () => answers(`http://127.0.0.1:${debug}/json/version`));
  const page = await Page.open(debug, url);

  await page.shot("1-empty");
  assert.equal(await page.run(`SET name "Hello world"`), "OK");
  assert.equal(await page.run("GET name"), `"Hello world"`);
  assert.equal(await page.run("TTL name"), "(integer) 600");
  assert.equal(await page.run("GET missing"), "(nil)");
  assert.match(await page.run("FLUSHALL"), /^\(error\) ERR this demo allows only/);

  // Text that would run as a script if it were ever used as HTML.
  const evil = `<img src=x onerror="window.hacked=1"><script>window.hacked=1</script>`;
  assert.equal(await page.run(`SET evil '${evil}'`), "OK");
  assert.equal(await page.run("GET evil"), JSON.stringify(evil));
  assert.match(await page.run(evil), /^\(error\)/);
  assert.equal(await page.eval("window.hacked"), undefined);
  assert.equal(await page.eval(`document.querySelectorAll("#screen img, #screen script, #log img, #log script").length`), 0);

  const log = (p = page) => p.eval(`[...document.querySelectorAll("#log span")].map((e) => e.textContent).join("\\n")`);
  assert.equal(await log(), `SET name "Hello world"\nSET evil '${evil}'`, "only changes are logged");
  await page.key("ArrowUp", 38);
  assert.equal(await page.eval(`document.getElementById("line").value`), evil);
  await page.eval(`document.getElementById("line").value = ""`);

  await until("stats", async () => (await page.text("keys")) === "2");
  assert.match(await page.text("memory"), /of 64\.0 MiB$/, "the memory limit is on");

  await sleep(2000); // lets the rate limit recover after the commands above
  await page.click("#crash");
  await until("crash result", async () => /^Back in \d+ ms\. All 2 keys checked are unchanged\.$/.test(await page.text("crash-note")));
  assert.match(await page.text("screen"), /name is still "Hello world"/);
  assert.match(await page.text("screen"), /evil is still/);
  assert.match(await log(), /Server killed\nBack in \d+ ms$/);
  assert.match(await page.text("crash"), /^Ready in \d+ s$/);
  assert.equal(await page.eval(`document.getElementById("crash").disabled`), true);
  assert.match(gateway.output, /crash requested/);
  await page.click(".examples button"); // SET city Tokyo
  await until("example", async () => (await log()).endsWith("SET city Tokyo"));
  await until("uptime starts again", async () => /^\d s$/.test(await page.text("uptime")));
  await page.shot("2-after-crash");
  assert.deepEqual(await page.eval(`document.fonts.ready.then(() => [...document.fonts].map((f) => f.status))`), ["loaded", "loaded"]);
  for (const scheme of ["light", "dark"]) {
    await page.call("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
    await sleep(300); // colours change slowly
    assert.deepEqual(await page.eval(`(${lowContrast})()`), [], `${scheme}: text that is hard to read`);
  }
  await page.shot("2-dark");
  await page.call("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] });

  // Another tab shares the minute, and is told how long to wait.
  const other = await Page.open(debug, url);
  await other.click("#crash");
  await until("refusal", async () => /Try again in \d+ s/.test(await other.text("crash-note")));
  assert.match(await other.text("crash"), /^Ready in \d+ s$/);

  // Nothing may be wider than a phone.
  await page.size(360, 800);
  assert.ok((await page.eval("document.documentElement.scrollWidth")) <= 360, "the page scrolls sideways on a phone");
  await page.shot("3-phone");

  // The manual opens a command in the console, but does not run it.
  for (const [width, scheme] of [[1280, "light"], [360, "dark"]]) {
    await other.size(width, 800);
    await other.call("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
    await other.call("Page.navigate", { url: `${url}manual` });
    await until("manual", () => other.eval(`document.title === "DuraKV manual" && document.readyState === "complete"`));
    assert.deepEqual(await other.eval(`(${lowContrast})()`), [], `manual, ${scheme}: text that is hard to read`);
    assert.ok((await other.eval("document.documentElement.scrollWidth")) <= width, `the manual scrolls sideways at ${width}`);
    assert.deepEqual(await other.eval(`[...document.querySelectorAll("section")].filter((s) => s.scrollHeight > s.clientHeight + 1).map((s) => s.id)`), [], "sections that overlap the next one");
    await other.shot(`4-manual-${scheme}`);
  }
  await other.click(`#save li:nth-child(3) a`);
  await until("console", () => other.eval(`document.getElementById("line")?.value === 'SET greeting "Hello world"'`));
  await sleep(300);
  assert.equal(await other.eval(`document.querySelectorAll("#screen .typed").length`), 0, "a link ran a command");

  // The browser itself refuses HTML made from text.
  assert.equal(await page.eval(`try { document.body.innerHTML = "x"; "allowed" } catch (e) { e.name }`), "TypeError");
  page.problems = page.problems.filter((p) => !p.includes("TrustedHTML"));

  await page.call("Page.bringToFront"); // hidden tabs don't poll
  gateway.kill("SIGTERM");
  await gateway.gone;
  await until("lost connection", async () => (await page.text("status")) === "No connection");
  assert.match(await page.run("GET name"), /Can’t reach the site/);
  assert.deepEqual([...page.problems, ...other.problems], [], "errors in the browser");
  console.log("ok");
} finally {
  for (const child of children) child.kill();
  await Promise.all(children.map((c) => c.gone));
  rmSync(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
}
