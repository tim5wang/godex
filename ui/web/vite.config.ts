import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  test: {
    exclude: ["e2e/**", "node_modules/**"],
  },
  build: {
    outDir: '../../internal/uiassets/embedded_dist',
    emptyOutDir: true,
    license: { fileName: ".vite/licenses.json" },
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (!id.includes("node_modules")) {
            return;
          }
          // flowgram.ai (incl. playground-react, whose package name contains
          // "react" and would otherwise be swallowed by the vendor-react rule
          // below, corrupting the react chunk export and causing
          // "Cannot read properties of undefined (reading 'useLayoutEffect')").
          // MUST be checked before the react rule.
          if (id.includes("@flowgram.ai") || id.includes("flowgram")) {
            return "vendor-flowgram";
          }
          if (id.includes("react-router") || id.includes("@remix-run")) {
            return "vendor-router";
          }
          if (id.includes("@tanstack/react-query")) {
            return "vendor-query";
          }
          if (id.includes("react-markdown") || id.includes("remark-gfm") || id.includes("remark-breaks") || id.includes("remark-math") || id.includes("rehype-katex") || id.includes("katex") || id.includes("unified") || id.includes("mdast") || id.includes("micromark")) {
            return "vendor-markdown";
          }
          if (id.includes("@ant-design/x")) {
            return "vendor-antd-x";
          }
          if (id.includes("antd") || id.includes("@ant-design") || id.includes("@rc-component") || id.includes("rc-")) {
            return "vendor-antd";
          }
          if (id.includes("zustand")) {
            return "vendor-state";
          }
          if (id.includes("react") || id.includes("scheduler")) {
            // Exclude packages that depend on antd to avoid circular deps
            if (id.includes("react-redux") || id.includes("@reduxjs/toolkit") || id.includes("use-sync-external-store") || id.includes("immer") || id.includes("redux")) {
              return "vendor-state";
            }
            return "vendor-react";
          }
          if (id.includes("@codemirror") || id.includes("@lezer")) {
            return "vendor-codemirror";
          }
        },
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      "/api": "http://127.0.0.1:8080",
      "/v1": "http://127.0.0.1:8080"
    }
  }
});
