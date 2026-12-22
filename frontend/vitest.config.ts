import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

export default defineConfig({
  plugins: [react()],
  test: {
    environment: "jsdom",
    // One jsdom environment per worker process instead of per file:
    // environment setup was ~80% of suite wall time. Files stay
    // isolated (fresh globals per file in vmThreads pools).
    pool: "vmThreads",
  },
});
