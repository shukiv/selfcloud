import { fileURLToPath } from "node:url";
import { defineConfig } from "vite";
import base from "../vite.config.ts";

const here = (path: string) => fileURLToPath(new URL(path, import.meta.url));

export default defineConfig({
  ...base,
  resolve: {
    ...base.resolve,
    alias: [
      { find: "/wails/runtime.js", replacement: here("./fakeRuntime.ts") },
      { find: "./bindings", replacement: here("./fakeBindings.ts") },
      { find: here("../src/bindings.ts"), replacement: here("./fakeBindings.ts") },
    ],
  },
  build: {
    ...base.build,
    outDir: "shots/dist",
    emptyOutDir: true,
    rolldownOptions: { ...base.build?.rolldownOptions, external: [] },
  },
});
