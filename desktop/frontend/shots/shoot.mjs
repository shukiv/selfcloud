import { spawn } from "node:child_process";
import { createServer } from "node:http";
import { mkdtemp, mkdir, readFile, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { setTimeout as delay } from "node:timers/promises";

const dist = path.resolve("shots/dist");
const output = path.join(os.homedir(), ".cache/selfcloud-gui1-shots/r3");
const profile = await mkdtemp(path.join(process.env.TMPDIR ?? os.tmpdir(), "selfcloud-gui1-shots-"));
await mkdir(output, { recursive: true });

const types = { ".css": "text/css", ".html": "text/html", ".js": "text/javascript", ".json": "application/json", ".png": "image/png", ".svg": "image/svg+xml" };
const server = createServer(async (request, response) => {
  try {
    const pathname = decodeURIComponent(new URL(request.url ?? "/", "http://127.0.0.1").pathname);
    const file = path.resolve(dist, `.${pathname === "/" ? "/index.html" : pathname}`);
    if (!file.startsWith(`${dist}${path.sep}`)) throw new Error("invalid path");
    const body = await readFile(file);
    response.writeHead(200, { "content-type": types[path.extname(file)] ?? "application/octet-stream" });
    response.end(body);
  } catch {
    response.writeHead(404);
    response.end("Not found");
  }
});

let chrome;
let socket;
try {
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("could not bind screenshot server");
  chrome = spawn("google-chrome", [
    "--headless=new", "--disable-gpu", "--no-sandbox", "--hide-scrollbars",
    "--window-size=420,640", "--force-device-scale-factor=1",
    "--remote-debugging-port=0", "--remote-allow-origins=*",
    `--user-data-dir=${profile}`, "about:blank",
  ], { stdio: "ignore" });
  chrome.on("error", (error) => { throw error; });

  let wsUrl;
  for (let attempt = 0; attempt < 100 && !wsUrl; attempt++) {
    try {
      const [port] = (await readFile(path.join(profile, "DevToolsActivePort"), "utf8")).trim().split("\n");
      const targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
      wsUrl = targets.find((target) => target.type === "page")?.webSocketDebuggerUrl;
    } catch {
      if (chrome.exitCode !== null) throw new Error(`google-chrome exited with ${chrome.exitCode}`);
      await delay(100);
    }
  }
  if (!wsUrl) throw new Error("timed out waiting for Chrome DevTools");
  socket = new WebSocket(wsUrl);
  await new Promise((resolve, reject) => {
    socket.addEventListener("open", resolve, { once: true });
    socket.addEventListener("error", reject, { once: true });
  });

  let nextID = 0;
  const pending = new Map();
  socket.addEventListener("message", (event) => {
    const message = JSON.parse(String(event.data));
    if (!message.id) return;
    const item = pending.get(message.id);
    if (!item) return;
    pending.delete(message.id);
    if (message.error) item.reject(new Error(message.error.message));
    else item.resolve(message.result);
  });
  const command = (method, params = {}) => new Promise((resolve, reject) => {
    const id = ++nextID;
    pending.set(id, { resolve, reject });
    socket.send(JSON.stringify({ id, method, params }));
  });
  const evaluate = async (expression) => {
    const result = await command("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
    if (result.exceptionDetails) throw new Error(result.exceptionDetails.text ?? "page evaluation failed");
    return result.result?.value;
  };
  await command("Page.enable");
  await command("Runtime.enable");
  await command("Emulation.setDeviceMetricsOverride", { width: 420, height: 640, deviceScaleFactor: 1, mobile: false });
  socket.addEventListener("message", (event) => {
    const message = JSON.parse(String(event.data));
    if (message.method === "Runtime.exceptionThrown") console.error(message.params.exceptionDetails.exception?.description ?? message.params.exceptionDetails.text ?? "page exception");
  });

  const scenes = [
    "signed-out", "waiting", "signed-in-empty", "two-mounts",
    "add-mount-modal", "settings", "about", "keychain-unavailable", "mounted", "fuse-missing", "windows-platform", "stale-mount",
  ];
  for (const scene of scenes) {
    const themePairs = ["signed-out", "two-mounts", "add-mount-modal"].includes(scene)
      ? [["en", "light"], ["he", "dark"], ["en", "dark"], ["he", "light"]]
      : [["en", "light"], ["he", "dark"]];
    for (const [lang, theme] of themePairs) {
      const url = `http://127.0.0.1:${address.port}/?scene=${scene}&lang=${lang}&theme=${theme}`;
      await command("Page.navigate", { url });
      await delay(100);
      await command("Page.reload", { ignoreCache: true });
      await delay(1300);
      if (scene === "waiting") {
        await evaluate(`(() => {
          const input = document.querySelector('input[placeholder="https://cloud.example"]');
          if (!input) return false;
          const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
          setter.call(input, 'https://cloud.example.com');
          input.dispatchEvent(new Event('input', { bubbles: true }));
          [...document.querySelectorAll('button')].find((button) => button.textContent.trim() === ${JSON.stringify(lang === "he" ? "כניסה" : "Sign in")})?.click();
          return true;
        })()`);
        await delay(500);
      }
      if (scene === "settings" || scene === "about") {
        const label = scene === "settings" ? (lang === "he" ? "הגדרות" : "Settings") : (lang === "he" ? "מידע" : "About");
        await evaluate(`[...document.querySelectorAll('.ant-tabs-tab')].find((tab) => tab.textContent.includes(${JSON.stringify(label)}))?.click()`);
        await delay(300);
      }
      if (scene === "add-mount-modal") {
        await evaluate(`[...document.querySelectorAll('button')].find((button) => button.textContent.includes(${JSON.stringify(lang === "he" ? "הוספת כונן" : "Add a mount")}))?.click()`);
        await delay(400);
        await evaluate(`document.querySelector('.ant-modal .ant-select-selector')?.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0 }))`);
        await evaluate(`(() => {
          const expected = ${JSON.stringify(lang === "he" ? "תיקייה" : "A folder")};
          const option = [...document.querySelectorAll('.ant-select-item-option')].find((item) => item.textContent.includes(expected));
          option?.click();
          return Boolean(option);
        })()`);
        await delay(350);
        await evaluate(`document.querySelectorAll('.ant-modal .ant-select-selector')[1]?.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0 }))`);
        await delay(200);
      }
      await delay(scene === "keychain-unavailable" ? 300 : 150);
      const { data } = await command("Page.captureScreenshot", { format: "png", fromSurface: true, captureBeyondViewport: false });
      const filename = `${String(scenes.indexOf(scene) + 1).padStart(2, "0")}-${scene}-${lang}-${theme}.png`;
      await writeFile(path.join(output, filename), Buffer.from(data, "base64"));
      console.log(path.join(output, filename));
    }
  }
} finally {
  socket?.close();
  if (chrome && chrome.exitCode === null) {
    await new Promise((resolve) => {
      chrome.once("exit", resolve);
      chrome.kill("SIGTERM");
      if (chrome.exitCode !== null) resolve();
    });
  }
  await new Promise((resolve) => server.close(resolve));
  await delay(300);
  await rm(profile, { recursive: true, force: true, maxRetries: 8, retryDelay: 250 });
}
