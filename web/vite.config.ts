import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import { fileURLToPath, URL } from "node:url"
import { readFile, writeFile } from "node:fs/promises"
import { resolve } from "node:path"
import { brotliCompressSync, gzipSync } from "node:zlib"
import { defineConfig } from "vite"

export default defineConfig({
  base: "./",
  build: {
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: "startup", test: /src\/lib\/startup\.ts$|preload-helper/, priority: 10 },
            { name: "router", test: /src\/(router\.ts|App\.tsx)$/ },
          ],
        },
      },
    },
  },
  plugins: [
    react(),
    tailwindcss(),
    {
      name: "compress-assets",
      apply: "build",
      enforce: "post",
      async writeBundle(options, bundle) {
        await Promise.all(
          Object.keys(bundle)
            .filter(name => /\.(js|css)$/.test(name))
            .map(async name => {
              const path = resolve(options.dir ?? "dist", name)
              const data = await readFile(path)
              await Promise.all([
                writeFile(`${path}.gz`, gzipSync(data)),
                writeFile(`${path}.br`, brotliCompressSync(data)),
              ])
            })
        )
      },
    },
  ],
  resolve: {
    alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) },
  },
  server: {
    proxy: {
      "/api": "http://localhost:7477",
      "/auth": "http://localhost:7477",
      "/health": "http://localhost:7477",
    },
  },
})
