import * as esbuild from "esbuild";
import { copyFileSync, mkdirSync, rmSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = dirname(fileURLToPath(import.meta.url));
const dist = resolve(root, "dist");

rmSync(dist, { recursive: true, force: true });
mkdirSync(dist, { recursive: true });
copyFileSync(resolve(root, "src/index.html"), resolve(dist, "index.html"));
copyFileSync(resolve(root, "src/styles.css"), resolve(dist, "styles.css"));
copyFileSync(
  resolve(root, "node_modules/bootstrap/dist/css/bootstrap.min.css"),
  resolve(dist, "bootstrap.min.css"),
);
copyFileSync(
  resolve(root, "node_modules/@xterm/xterm/css/xterm.css"),
  resolve(dist, "xterm.css"),
);

await esbuild.build({
  entryPoints: { app: resolve(root, "src/main.ts") },
  bundle: true,
  outdir: dist,
  splitting: true,
  chunkNames: "chunks/[name]-[hash]",
  format: "esm",
  target: ["es2022"],
  sourcemap: false,
  minify: process.env.SAGITTARIUS_DEV !== "1",
  logLevel: "info",
});
