import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { checkGuide } from "./check-product-guide.mjs";

const guide = readFileSync(new URL("../website/index.md", import.meta.url), "utf8");

test("the imported guide keeps its anchors, verification order, success and citations", () => {
  checkGuide(guide);
  const checksum = "sha256sum --ignore-missing --check checksums.txt";
  const attestation = "gh attestation verify frostyard-updex_2.4.1_amd64.deb --repo frostyard/updex";
  for (const [before, after, diagnostic] of [
    ["## Everyday commands", "## Common commands", /Everyday commands.*anchor/],
    [`${checksum}\n${attestation}`, `${attestation}\n${checksum}`, /commands in order/],
    ["checksum says `OK`", "checksum prints a line", /success indicator/],
    ["](https://github.com/frostyard/updex/blob/28f1b87e4102cb3654af51e268d60f49205203d6/docs/specs/last-run-record.md)",
      "](https://github.com/frostyard/updex/blob/main/docs/specs/last-run-record.md)", /immutable citation/],
  ]) {
    assert.ok(guide.includes(before), before);
    assert.throws(() => checkGuide(guide.replaceAll(before, after)), diagnostic);
  }
});

test("PR and merge group check exact commits and require a decision for code-only changes", t => {
  const repo = mkdtempSync(join(tmpdir(), "updex-docs-impact-"));
  t.after(() => rmSync(repo, { recursive: true, force: true }));
  const git = (...args) => execFileSync("git", args, { cwd: repo, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
  const write = (path, value) => writeFileSync(join(repo, path), value);
  const commit = message => {
    git("add", ".");
    git("commit", "-m", message);
    return git("rev-parse", "HEAD");
  };
  const eventPath = join(repo, ".git", "event.json");
  function check(name, head, event, diagnostic) {
    writeFileSync(eventPath, JSON.stringify(event));
    const result = spawnSync(process.execPath, ["scripts/check-product-guide.mjs"], {
      cwd: repo, encoding: "utf8",
      env: { ...process.env, GITHUB_EVENT_NAME: name, GITHUB_SHA: head, GITHUB_EVENT_PATH: eventPath },
    });
    const output = result.stdout + result.stderr;
    assert.equal(result.status, diagnostic ? 1 : 0, output);
    assert.match(output, diagnostic ?? new RegExp(head));
  }
  const pr = (base, head, branchHead, diagnostic) => check("pull_request", head, {
    pull_request: { base: { sha: base }, head: { sha: branchHead } },
  }, diagnostic);
  const queue = (base, head, diagnostic) => check("merge_group", head, {
    merge_group: { base_sha: base, head_sha: head },
  }, diagnostic);

  git("init", "--initial-branch=main");
  git("config", "user.name", "Docs fixture");
  git("config", "user.email", "docs@example.invalid");
  git("config", "commit.gpgSign", "false");
  for (const path of ["scripts", "website", ".github/docs-impact"]) mkdirSync(join(repo, path), { recursive: true });
  cpSync(new URL("./check-product-guide.mjs", import.meta.url), join(repo, "scripts/check-product-guide.mjs"));
  write("website/index.md", guide);
  const base = commit("base");

  git("switch", "-c", "product-change");
  write("product.go", "package product\nconst Default = 1\n");
  const noDecision = commit("public behavior");
  git("switch", "main");
  git("merge", "--no-ff", "--no-edit", "product-change");
  pr(base, git("rev-parse", "HEAD"), noDecision, /Update the affected website guide/);

  git("switch", "product-change");
  write(".github/docs-impact/default.md", "# Docs impact\n\nThe existing guide does not promise a default.\n");
  const decision = commit("record decision");
  git("switch", "--detach", base);
  git("merge", "--no-ff", "--no-edit", "product-change");
  const testMerge = git("rev-parse", "HEAD");
  pr(base, testMerge, decision);
  pr(base, testMerge, noDecision, /event base and PR head as its parents/);
  pr(base, noDecision, decision, /exact GitHub event/);

  git("switch", "--detach", base);
  git("merge", "--squash", "product-change");
  const queued = commit("queued with rationale");
  queue(base, queued);
  check("merge_group", queued, { merge_group: { base_sha: base, head_sha: testMerge } }, /exact GitHub event/);

  write("website/index.md", guide + "\n");
  const docsOnly = commit("another PR edits docs");
  write("product.go", "package product\nconst Default = 2\n");
  const uncovered = commit("another PR changes code");
  queue(base, uncovered, /Update the affected website guide/);
  queue(base, docsOnly, /exact GitHub event/);
});
