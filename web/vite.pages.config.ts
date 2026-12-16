import { fileURLToPath } from "node:url";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

export default defineConfig({
  root: fileURLToPath(new URL("./site", import.meta.url)),
  base: "./",
  publicDir: false,
  plugins: [react(), tailwindcss()],
  build: {
    outDir: fileURLToPath(new URL("./dist-pages", import.meta.url)),
    emptyOutDir: true,
    rollupOptions: {
      input: [
        fileURLToPath(new URL("./site/index.html", import.meta.url)),
        fileURLToPath(new URL("./site/demo/index.html", import.meta.url)),
      ],
    },
  },
});
