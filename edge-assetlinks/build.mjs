import fs from "node:fs";
import path from "node:path";
import { stripTypeScriptTypes } from "node:module";
import { fileURLToPath, pathToFileURL } from "node:url";

const rootDir = path.dirname(fileURLToPath(import.meta.url));
const configUrl = pathToFileURL(path.join(rootDir, "cloudflare.config.ts")).href;
const { default: config } = await import(configUrl);

if (!config?.worker?.entrypoint) {
  throw new Error("cloudflare.config.ts must define worker.entrypoint");
}

const DEFAULT_SHA256_PLACEHOLDER =
  "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF";

const entryPath = path.resolve(rootDir, config.worker.entrypoint);
const sourceTs = fs.readFileSync(entryPath, "utf8");
let compiledJs = stripTypeScriptTypes(sourceTs, { mode: "strip" });

const sha256FromEnv = process.env.AGY_REMOTE_SHA256_COLON?.trim();
if (sha256FromEnv) {
  if (!/^([0-9A-Fa-f]{2}:){31}[0-9A-Fa-f]{2}$/.test(sha256FromEnv)) {
    throw new Error(
      "AGY_REMOTE_SHA256_COLON must be a 32-byte colon-separated SHA-256 fingerprint"
    );
  }
  compiledJs = compiledJs.replaceAll(
    DEFAULT_SHA256_PLACEHOLDER,
    sha256FromEnv.toUpperCase()
  );
}

const { entrypoint: _entrypoint, ...workerConfig } = config.worker;
const outputRoot = path.join(rootDir, ".cloudflare", "output", "v0");
const workerDir = path.join(outputRoot, "workers", "default");
const bundleDir = path.join(workerDir, "bundle");

fs.rmSync(path.join(rootDir, ".cloudflare", "output"), {
  recursive: true,
  force: true,
});
fs.mkdirSync(bundleDir, { recursive: true });

fs.writeFileSync(
  path.join(outputRoot, "config.json"),
  JSON.stringify(
    {
      accountId: config.accountId,
      buildContext: {
        isPreview: false,
      },
    },
    null,
    2
  )
);

fs.writeFileSync(
  path.join(workerDir, "worker.config.json"),
  JSON.stringify(
    {
      ...workerConfig,
      manifest: {
        type: "complete",
        mainModule: "index.mjs",
        modules: {
          "index.mjs": {
            type: "esm",
          },
        },
      },
    },
    null,
    2
  )
);

fs.writeFileSync(path.join(bundleDir, "index.mjs"), compiledJs);
console.log("Built Cloudflare Build Output v0 at .cloudflare/output/v0");
