const accountId =
  process.env.CLOUDFLARE_ACCOUNT_ID ?? "YOUR_CLOUDFLARE_ACCOUNT_ID";
const remoteHost = process.env.AGY_REMOTE_HOST ?? "rc.example.com";
const remoteZone = process.env.AGY_REMOTE_ZONE ?? "example.com";

export default {
  accountId,
  worker: {
    name: "agy-remote-assetlinks",
    entrypoint: "./src/index.ts",
    compatibilityDate: "2026-12-08",
    workersDev: false,
    previewUrls: false,
    observability: {
      enabled: true,
      logs: {
        enabled: true,
        invocationLogs: true,
      },
      traces: {
        enabled: true,
      },
    },
    triggers: [
      {
        type: "fetch" as const,
        pattern: `${remoteHost}/.well-known/assetlinks.json`,
        zone: remoteZone,
      },
    ],
  },
};
