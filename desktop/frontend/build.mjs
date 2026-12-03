import * as esbuild from "esbuild";
import { copyFileSync, mkdirSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = dirname(fileURLToPath(import.meta.url));
const dist = resolve(root, "dist");

mkdirSync(dist, { recursive: true });
copyFileSync(resolve(root, "src/index.html"), resolve(dist, "index.html"));
copyFileSync(resolve(root, "src/styles.css"), resolve(dist, "styles.css"));
copyFileSync(
  resolve(root, "node_modules/bootstrap/dist/css/bootstrap.min.css"),
  resolve(dist, "bootstrap.min.css"),
);

await esbuild.build({
  entryPoints: [resolve(root, "src/main.ts")],
  bundle: true,
  outfile: resolve(dist, "app.js"),
  format: "esm",
  target: ["es2022"],
  sourcemap: false,
  minify: false,
  logLevel: "info",
});
