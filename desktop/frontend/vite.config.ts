import { defineConfig } from "vite";
export default defineConfig({ root: ".", build: { outDir: "dist", emptyOutDir: true, rolldownOptions: { external: ["/wails/runtime.js"] } } });
