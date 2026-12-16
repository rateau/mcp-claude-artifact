import assert from "node:assert/strict";
import test from "node:test";
import { guessContentType, isTextType } from "../src/text.js";

test("design artboards stay text when the manifest type is generic or unknown", () => {
  assert.equal(guessContentType("project/Main.dc.html", "application/octet-stream"), "text/html");
  assert.equal(guessContentType("project/Main.dc.html", "application/vnd.claude.design"), "text/html");
  assert.equal(guessContentType("project/Main.dc.html", "text/html; charset=utf-8"), "text/html; charset=utf-8");
  assert.equal(isTextType(guessContentType("project/theme.css", "application/octet-stream")), true);
  assert.equal(guessContentType("project/logo.png", "application/octet-stream"), "image/png");
  assert.equal(guessContentType("project/logo.png", "image/png"), "image/png");
  assert.equal(isTextType(guessContentType("project/logo.png")), false);
});
