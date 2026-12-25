// Zero-external-dependency syntax gate for family management GUI and community plugin scripts.
const assert = require("node:assert/strict");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");

const repoRoot = path.resolve(__dirname, "../../..");

function extractInlineScripts(htmlPath) {
  const html = fs.readFileSync(htmlPath, "utf8");
  const scripts = [];
  const re = /<script\b([^>]*)>([\s\S]*?)<\/script>/gi;
  let match;
  let index = 0;
  while ((match = re.exec(html)) !== null) {
    const attrs = match[1] || "";
    if (/\bsrc\s*=/i.test(attrs)) continue;
    const code = match[2];
    if (!code.trim()) continue;
    const lineOffset = html.slice(0, match.index).split("\n").length - 1;
    scripts.push({ index: ++index, lineOffset, code });
  }
  return scripts;
}

function checkInlineHtml(relPath) {
  const fullPath = path.join(repoRoot, relPath);
  const scripts = extractInlineScripts(fullPath);
  assert.ok(scripts.length >= 1, `${relPath} must contain at least one inline <script> block`);
  for (const s of scripts) {
    assert.doesNotThrow(
      () => new vm.Script(s.code, { filename: `${relPath}#script-${s.index}`, lineOffset: s.lineOffset }),
      `${relPath} inline script #${s.index} must have valid JS syntax`
    );
  }
}

function checkScriptFile(relPath) {
  const fullPath = path.join(repoRoot, relPath);
  assert.ok(fs.existsSync(fullPath), `${relPath} must exist`);
  try {
    execFileSync(process.execPath, ["--check", fullPath], { encoding: "utf8", stdio: "pipe" });
  } catch (err) {
    const detail = (err.stderr || err.stdout || err.message || "").trim();
    assert.fail(`${relPath} failed node --check:\n${detail}`);
  }
}

test("inline <script> blocks in internal/gui/family.html parse cleanly", () => {
  checkInlineHtml("internal/gui/family.html");
});

test("inline <script> blocks in community-plugins/family-usage/panel.html parse cleanly", () => {
  checkInlineHtml("community-plugins/family-usage/panel.html");
});

test("standalone JS/MJS/CJS frontend files pass node --check", () => {
  for (const rel of [
    "community-plugins/family-usage/page/boot.js",
    "community-plugins/family-usage/host.mjs",
    "internal/gui/assets/plugins/library/artifacts.js",
    "internal/gui/testdata/family.cjs",
    "internal/gui/testdata/family-dashboard.cjs"
  ]) {
    checkScriptFile(rel);
  }
});
