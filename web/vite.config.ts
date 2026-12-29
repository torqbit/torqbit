import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [react()],
  server: {
    // `torqbit serve --demo --data-dir ./data` in another terminal.
    proxy: { "/api": "http://127.0.0.1:8081" },
  },
  build: {
    // The server's content security policy allows files, not inline code.
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    license: { fileName: "licenses/packages.md" },
  },
});
