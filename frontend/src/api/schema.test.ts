// @vitest-environment node
import { readFileSync } from "node:fs";

import { describe, expect, expectTypeOf, it } from "vitest";

import type {
  DownloadLimitsOut,
  PlaybackActiveOut,
  TitleKind,
  TitleOut,
} from "./client";

interface OpenapiSpec {
  paths: Record<string, unknown>;
  components: { schemas: Record<string, unknown> };
}

const spec: OpenapiSpec = JSON.parse(
  readFileSync(
    new URL("../../../testdata/parity/openapi-go.json", import.meta.url),
    "utf8",
  ),
) as OpenapiSpec;

const schemaSource = readFileSync(new URL("./schema.ts", import.meta.url), "utf8");

function generatedPaths(): string[] {
  const block = schemaSource.slice(
    schemaSource.indexOf("export interface paths"),
    schemaSource.indexOf("export type webhooks"),
  );
  return [...block.matchAll(/^ {2}"([^"]+)": \{$/gm)].map((match) => match[1]);
}

function generatedSchemas(): string[] {
  const start = schemaSource.indexOf("  schemas: {");
  const block = schemaSource.slice(
    start,
    schemaSource.indexOf("\n  responses:", start),
  );
  return [...block.matchAll(/^ {4}(\w+): \{$/gm)].map((match) => match[1]);
}

describe("generated OpenAPI schema", () => {
  it("covers every path in the Go spec", () => {
    const generated = generatedPaths();
    for (const path of Object.keys(spec.paths)) {
      expect(generated).toContain(path);
    }
    expect(generated).toHaveLength(Object.keys(spec.paths).length);
  });

  it("covers every component schema in the Go spec", () => {
    const generated = generatedSchemas();
    for (const name of Object.keys(spec.components.schemas)) {
      expect(generated).toContain(name);
    }
    expect(generated).toHaveLength(Object.keys(spec.components.schemas).length);
  });

  it("includes the core paths the client uses", () => {
    const generated = generatedPaths();
    expect(generated).toContain("/api/health");
    expect(generated).toContain("/api/titles");
    expect(generated).toContain("/api/titles/{title_id}");
    expect(generated).toContain("/api/downloads");
    expect(generated).toContain("/api/downloads/limits");
  });

  it("leaves the downloads SSE stream runtime-only (absent from the spec)", () => {
    expect(Object.keys(spec.paths)).not.toContain("/api/downloads/stream");
    expect(generatedPaths()).not.toContain("/api/downloads/stream");
  });
});

describe("Python-era shapes the client must keep accepting", () => {
  it("keeps enum unions narrow over the generated plain strings", () => {
    expectTypeOf<TitleOut["kind"]>().toEqualTypeOf<TitleKind>();
  });

  it("accepts a title without the additive Go fields", () => {
    const legacy: TitleOut = {
      id: 1,
      kind: "tv",
      name: "Example",
      year: 2024,
      synopsis: null,
      poster_relpath: null,
      backdrop_relpath: null,
      tvmaze_id: null,
      tmdb_id: null,
      source_url: null,
      created_at: "2024-01-01T00:00:00Z",
      metadata_complete: true,
    };
    expect(legacy.id).toBe(1);
  });

  it("accepts an idle playback session and limits without queue_paused", () => {
    const idle: PlaybackActiveOut = { session: null };
    const limits: DownloadLimitsOut = {
      max_overall_download_limit_kbps: 0,
      max_concurrent_downloads: 3,
      connections_per_file: 8,
    };
    expect(idle.session).toBeNull();
    expect(limits.queue_paused).toBeUndefined();
  });
});
