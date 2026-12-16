import assert from "node:assert/strict";
import test from "node:test";
import { ArtifactError } from "../src/errors.js";
import { parseArtifactRef } from "../src/ref.js";

const UUID = "f4b247fd-1f87-45d4-aa06-1c6fc0a8dfaf";
const SHORT = "XDY9dmBbcMBXqcRvYw8xJ2";

test("decodes both Claude artifact URL forms and drops the artboard fragment", () => {
  const fromShort = parseArtifactRef(`https://claude.ai/artifact/${SHORT}#artboard-onboarding`);
  const fromCode = parseArtifactRef(
    `https://claude.ai/code/artifact/${UUID.toUpperCase()}/#artboard-home?unused=1`,
  );
  assert.equal(fromShort.slug, UUID);
  assert.equal(fromCode.slug, UUID);
  assert.equal(fromShort.canonicalUrl, `https://claude.ai/code/artifact/${UUID}`);
  assert.equal(fromCode.canonicalUrl, fromShort.canonicalUrl);
  assert.equal(fromShort.shareKey, undefined);
  assert.equal(JSON.stringify(fromShort).includes("artboard"), false);
  assert.equal(JSON.stringify(fromCode).includes("unused"), false);
});

test("accepts a bare UUID, a bare short id, www, and a sentence that contains one link", () => {
  assert.equal(parseArtifactRef(UUID).slug, UUID);
  assert.equal(parseArtifactRef(SHORT).slug, UUID);
  assert.equal(parseArtifactRef(`https://www.claude.ai/artifact/${SHORT}`).slug, UUID);
  const embedded = parseArtifactRef(
    `Implémente ce design ${`https://claude.ai/artifact/${SHORT}#artboard-1`} dans le repo`,
  );
  assert.equal(embedded.slug, UUID);
});

test("keeps a share key out of the canonical URL", () => {
  const ref = parseArtifactRef(`https://claude.ai/artifact/${SHORT}?sk=abcdefghijklmnop#artboard-2`);
  assert.equal(ref.slug, UUID);
  assert.equal(ref.shareKey, "abcdefghijklmnop");
  assert.equal(ref.canonicalUrl.includes("sk="), false);
  assert.equal(ref.canonicalUrl.includes("artboard"), false);
});

test("rejects other hosts, http, userinfo, a bad share key, and several links", () => {
  assert.throws(
    () => parseArtifactRef("https://evil.example/artifact/" + SHORT),
    (error: unknown) => error instanceof ArtifactError && error.code === "invalid_ref",
  );
  assert.throws(() => parseArtifactRef("http://claude.ai/artifact/" + SHORT), (error: unknown) =>
    error instanceof ArtifactError && /https/.test(error.message),
  );
  assert.throws(() => parseArtifactRef("https://user:pw@claude.ai/artifact/" + SHORT), (error: unknown) =>
    error instanceof ArtifactError && error.code === "invalid_ref",
  );
  assert.throws(
    () => parseArtifactRef(`https://claude.ai/artifact/${SHORT}?sk=short`),
    (error: unknown) => error instanceof ArtifactError && !error.message.includes("short"),
  );
  assert.throws(
    () =>
      parseArtifactRef(
        `https://claude.ai/artifact/${SHORT} and https://claude.ai/code/artifact/${UUID}`,
      ),
    (error: unknown) => error instanceof ArtifactError && /Several/.test(error.message),
  );
});

test("known uuid58 vectors decode to the UUID", () => {
  assert.equal(parseArtifactRef("1111111111111111111111").slug, "00000000-0000-0000-0000-000000000000");
  assert.equal(parseArtifactRef("YcVfxkQb6JRzqk5kF2tNLv").slug, "ffffffff-ffff-ffff-ffff-ffffffffffff");
});

test("overflowing short ids are rejected", () => {
  assert.throws(() => parseArtifactRef("zzzzzzzzzzzzzzzzzzzzzz"), ArtifactError);
});
