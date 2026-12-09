import assert from "node:assert/strict";
import { describe, it } from "node:test";
import worker from "./index.ts";

const EXPECTED_SHA256 =
  "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF";

describe("edge-assetlinks Worker", () => {
  it("returns 200 and valid Digital Asset Links JSON for GET /.well-known/assetlinks.json", async () => {
    const req = new Request(
      "https://rc.example.com/.well-known/assetlinks.json",
      { method: "GET" }
    );
    const res = await worker.fetch(req);

    assert.equal(res.status, 200);
    assert.equal(
      res.headers.get("content-type"),
      "application/json; charset=utf-8"
    );
    assert.equal(res.headers.get("cache-control"), "public, max-age=3600");

    const body = await res.json();
    assert.ok(Array.isArray(body));
    assert.equal(body.length, 1);
    assert.deepEqual(body[0], {
      relation: [
        "delegate_permission/common.handle_all_urls",
        "delegate_permission/common.get_login_creds",
      ],
      target: {
        namespace: "android_app",
        package_name: "app.agyremote.android",
        sha256_cert_fingerprints: [EXPECTED_SHA256],
      },
    });
  });

  it("supports HEAD /.well-known/assetlinks.json with matching headers and empty body", async () => {
    const req = new Request(
      "https://rc.example.com/.well-known/assetlinks.json",
      { method: "HEAD" }
    );
    const res = await worker.fetch(req);

    assert.equal(res.status, 200);
    assert.equal(
      res.headers.get("content-type"),
      "application/json; charset=utf-8"
    );
    assert.equal(res.headers.get("cache-control"), "public, max-age=3600");
    assert.equal(await res.text(), "");
  });

  it("returns 404 for non-matching paths", async () => {
    for (const path of ["/", "/ws", "/api/health", "/.well-known/other.json"]) {
      const req = new Request(`https://rc.example.com${path}`, {
        method: "GET",
      });
      const res = await worker.fetch(req);
      assert.equal(res.status, 404, `expected 404 for ${path}`);
    }
  });

  it("returns 405 for unsupported methods on /.well-known/assetlinks.json", async () => {
    const req = new Request(
      "https://rc.example.com/.well-known/assetlinks.json",
      { method: "POST" }
    );
    const res = await worker.fetch(req);
    assert.equal(res.status, 405);
    assert.equal(res.headers.get("allow"), "GET, HEAD");
  });
});
