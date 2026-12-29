import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  server: {
    // Needs the server in another terminal, see "Development" in README.md.
    proxy: { "/api": "http://127.0.0.1:8081" },
  },
  build: {
    // The server's content security policy allows files, not inline code.
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    license: { fileName: "licenses/packages.md" },
  },
});
