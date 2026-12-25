import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// npm run build and npm run dev:voicemail, in web/.
export default defineConfig({
  root: import.meta.dirname,
  plugins: [react()],
  server: { proxy: { "/api": "http://127.0.0.1:8086" } },
});
