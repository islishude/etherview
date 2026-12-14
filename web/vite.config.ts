import { fileURLToPath, URL } from "node:url";
import { relative } from "node:path";

import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import type { Plugin } from "vite";
import { defineConfig } from "vitest/config";
import { brandingPlugin } from "./scripts/branding.ts";

const KiB = 1024;

function applicationDependencyCycles(): Plugin {
  return {
    name: "application-dependency-cycles",
    apply: "build",
    generateBundle() {
      const root = this.environment.config.root;
      const modules = new Set(
        [...this.getModuleIds()].filter((id) => {
          const path = relative(root, id).replaceAll("\\", "/");
          return path.startsWith("src/") && /\.[cm]?[jt]sx?$/u.test(path);
        }),
      );
      const visited = new Set<string>();
      const active = new Set<string>();
      const visit = (id: string) => {
        if (active.has(id)) {
          const chain = [...active, id].map((module) => relative(root, module));
          this.error(`application dependency cycle: ${chain.join(" -> ")}`);
        }
        if (visited.has(id)) return;
        visited.add(id);
        active.add(id);
        const info = this.getModuleInfo(id);
        if (info) {
          for (const dependency of [...info.importedIds, ...info.dynamicallyImportedIds]) {
            if (modules.has(dependency)) visit(dependency);
          }
        }
        active.delete(id);
      };
      for (const id of modules) visit(id);
    },
  };
}

export default defineConfig({
  plugins: [
    brandingPlugin(),
    tailwindcss(),
    react(),
    applicationDependencyCycles(),
    {
      name: "detail-route-module-evidence",
      generateBundle(_options, bundle) {
        const root = fileURLToPath(new URL(".", import.meta.url));
        const modules = Object.fromEntries(
          Object.values(bundle)
            .filter((output) => output.type === "chunk")
            .map((chunk) => [
              chunk.fileName,
              Object.entries(chunk.modules)
                .filter(([, module]) => module.renderedLength > 0)
                .map(([id]) => relative(root, id).replaceAll("\\", "/"))
                .filter((id) => id.startsWith("src/"))
                .sort(),
            ]),
        );
        this.emitFile({
          type: "asset",
          fileName: ".vite/module-graph.json",
          source: JSON.stringify(modules),
        });
      },
    },
  ],
  resolve: {
    alias: {
      "@": fileURLToPath(new URL("./src", import.meta.url)),
    },
  },
  worker: {
    plugins: () => [applicationDependencyCycles()],
    format: "es",
    // Root-level entries give service workers root scope without production header overrides.
    rolldownOptions: { output: { entryFileNames: "[name].js" } },
  },
  server: {
    headers: { "Service-Worker-Allowed": "/" },
    proxy: {
      "/api": {
        target: "http://localhost:8080",
        changeOrigin: false,
      },
    },
  },
  preview: {
    proxy: {
      "/api": {
        target: "http://localhost:8080",
        changeOrigin: false,
      },
    },
  },
  build: {
    manifest: true,
    outDir: "dist",
    emptyOutDir: true,
    assetsInlineLimit: 0,
    sourcemap: false,
    target: "es2024",
    rollupOptions: {
      output: {
        assetFileNames: "assets/[name]-[hash][extname]",
        chunkFileNames: "assets/[name]-[hash].js",
        entryFileNames: "assets/[name]-[hash].js",
      },
    },
    rolldownOptions: {
      output: {
        codeSplitting: {
          includeDependenciesRecursively: true,
          groups: [
            {
              // Shell styling must not pull route-only Radix tabs or QR rendering.
              name: "ui-utils",
              test: /node_modules[\\/](?:class-variance-authority|clsx|tailwind-merge|@radix-ui[\\/](?:react-slot|react-compose-refs))(?:[\\/]|$)/,
              priority: 55,
              entriesAware: true,
              includeDependenciesRecursively: false,
            },
            {
              name: "ui-tabs",
              test: /node_modules[\\/]@radix-ui[\\/]/,
              priority: 54,
              includeDependenciesRecursively: false,
            },
            {
              // Keep the Viem/Ox normalization wrappers and tables behind ENS search.
              name: "ens-normalize",
              test: /node_modules[\\/](?:@adraffy[\\/]ens-normalize|viem[\\/]_esm[\\/]utils[\\/]ens[\\/]normalize\.js|ox[\\/]_esm[\\/]core[\\/]Ens\.js)/,
              priority: 60,
              includeDependenciesRecursively: false,
            },
            {
              name: "react-vendor",
              test: /node_modules[\\/](?:react|react-dom|scheduler)(?:[\\/]|$)/,
              priority: 50,
            },

            {
              name: "tanstack-vendor",
              test: /node_modules[\\/]@tanstack[\\/]/,
              priority: 40,
            },

            {
              name: "codemirror-vendor",
              test: /node_modules[\\/](?:@codemirror|@lezer|@replit[\\/]codemirror-lang-solidity)(?:[\\/]|$)/,
              priority: 45,
            },

            {
              name: "zrender-vendor",
              test: /node_modules[\\/]zrender(?:[\\/]|$)/,
              priority: 45,
              // Keep shared tslib helpers here so zrender never imports ECharts.
              includeDependenciesRecursively: true,
            },

            {
              name: "echarts-vendor",
              test: /node_modules[\\/]echarts(?:[\\/]|$)/,
              priority: 40,
            },

            {
              // Keep top-up dependencies out of the initial wallet bundle.
              name: "web3-vendor",
              entriesAware: true,
              test: /node_modules[\\/](?:viem|ox|abitype|@noble|@scure)(?:[\\/]|$)/,
              priority: 40,
            },

            {
              name: "x402-vendor",
              test: /node_modules[\\/]@x402[\\/]/,
              priority: 45,
              includeDependenciesRecursively: false,
            },

            {
              name: "support-vendor",
              test: /node_modules[\\/](?:i18next|react-i18next)(?:[\\/]|$)/,
              priority: 30,
            },

            {
              name: "vendor",
              // Let Lucide follow its consumers instead of pulling the entire shared
              // vendor group (including route-only QR rendering) into the shell.
              test: (id) => /node_modules/.test(id) && !/[\\/]lucide-react[\\/]/.test(id),
              priority: 10,
              minSize: 20 * KiB,
              maxSize: 350 * KiB,
            },
          ],
        },
      },
    },
  },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    setupFiles: ["./src/test/setup.ts"],
    restoreMocks: true,
    clearMocks: true,
  },
});
