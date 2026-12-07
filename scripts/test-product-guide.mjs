import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { checkGuide } from "./check-product-guide.mjs";

const guide = readFileSync(new URL("../website/index.md", import.meta.url), "utf8");
const countLine = "website/index.md: checked 11 anchors, 14 facts, 28 citations and 5 install commands.";
const releaseUrl = "https://github.com/frostyard/updex/releases/tag/v2.4.1";
const refusal = "Extension docker (version 5+29.9.1-1~debian.13~trixie) is active. Removing requires --force and a reboot to take effect.";
const invalidGuide = guide.replace("## Everyday commands", "## Common commands");
const invalidAnchor = /website\/index\.md: keep the “Everyday commands” anchor/;

test("the imported guide reports counts for the required checks", () => {
  assert.deepEqual(checkGuide(guide), { anchors: 11, facts: 14, citations: 28, installCommands: 5 });
});

for (const fact of [
  "updex features rollback", "sudo updex daemon enable", "sudo updex --dry-run daemon enable",
  "updex-update.timer", "--no-refresh", "updex-suite-switch.service", "systemd older than 258",
  "keep the newest one of each other suite", "AllowUnsigned", "/etc/updex/catalogs.d/",
  "PENDING REBOOT:", "From v2.2.0", "specifier %w is empty: os-release has no VERSION_ID",
]) {
  test(`guide rejects missing behavior fact: ${fact}`, () => {
    const phrase = new RegExp(fact.split(" ").map(RegExp.escape).join("\\s+"), "g");
    const changed = guide.replace(phrase, "changed behavior");
    assert.notEqual(changed, guide);
    assert.throws(() => checkGuide(changed), {
      message: `website/index.md: keep the documented Updex behavior ${JSON.stringify(fact)}.`,
    });
  });
}

const checksum = "sha256sum --ignore-missing --check checksums.txt";
const attestation = "gh attestation verify frostyard-updex_2.4.1_amd64.deb --repo frostyard/updex";
const installCommand = "sudo apt install ./frostyard-updex_2.4.1_amd64.deb";
const beforeCatalogs = text => guide.replace("## Catalogs", `${text}\n\n## Catalogs`);
const fence = "`".repeat(3);
const citation = "](https://github.com/frostyard/updex/blob/28f1b87e4102cb3654af51e268d60f49205203d6/docs/specs/last-run-record.md)";
for (const [name, mutation, diagnostic] of [
  ["missing anchor", invalidGuide, invalidAnchor],
  ["out-of-order verification", guide.replace(`${checksum}\n${attestation}`, `${attestation}\n${checksum}`), /commands in order/],
  ["inexact removal refusal", guide.replace(refusal, refusal.replace("and a reboot", "or a reboot")), /keep the exact refusal/],
  ["wrong install release link", guide.replace(`](${releaseUrl})`, `](${releaseUrl.replace("v2.4.1", "v2.4.0")})`), /restore the install release link/],
  ["bare URL in place of the install release link", guide.replace(`[v2.4.1 release](${releaseUrl})`, releaseUrl), /restore the install release link/],
  ["missing checksum success indicator", guide.replace("checksum says `OK`", "checksum prints a line"), /success indicator/],
  ["missing attestation success indicator", guide.replace("attestation passes", "attestation runs"), /success indicator/],
  ["missing installed version indicator", guide.replace("`updex --version` should show `2.4.1`", "`updex --version` prints a version"), /success indicator/],
  ["conflicting package in install text", beforeCatalogs("Package: `other-updex_2.4.1_amd64.deb`."), /keep the install example consistent/],
  ["conflicting version in install text", beforeCatalogs("Package version v2.4.2."), /keep the install example consistent/],
  ["second install command in sh", beforeCatalogs(`${fence}sh\n${installCommand}\n${fence}`), /commands in order/],
  ["second install command in a longer shell-session fence", beforeCatalogs(`~~~~shell-session\n$ ${installCommand}\n~~~~~`), /commands in order/],
  ["second install command in an unrecognized code language", beforeCatalogs(`${fence}example\n${installCommand}\n${fence}`), /commands in order/],
  ["mutable citation", guide.replaceAll(citation, citation.replace("28f1b87e4102cb3654af51e268d60f49205203d6", "main")), /immutable citation/],
]) {
  test(`guide rejects ${name}`, () => {
    assert.notEqual(mutation, guide);
    assert.throws(() => checkGuide(mutation), diagnostic);
  });
}

const freshPath = ".github/docs-impact/default.md";
const oldPath = ".github/docs-impact/previous.md";
const rationale = "# Docs impact\n\nThe existing guide does not promise a default.\n";
const missingDecision = /Update the affected website guide/;

function fixture(t) {
  const repo = mkdtempSync(join(tmpdir(), "updex-docs-impact-"));
  t.after(() => rmSync(repo, { recursive: true, force: true }));
  const git = (...args) => execFileSync("git", args, { cwd: repo, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
  const write = (path, value) => writeFileSync(join(repo, path), value);
  const remove = path => rmSync(join(repo, path));
  const symlink = (target, path) => symlinkSync(target, join(repo, path));
  const eventPath = join(repo, ".git", "event.json");
  function commit(message) {
    git("add", ".");
    git("commit", "-m", message);
    return git("rev-parse", "HEAD");
  }
  function commitFrom(parent, message, edit) {
    git("switch", "--detach", parent);
    edit({ write, remove, symlink });
    return commit(message);
  }
  function check(name, head, event, diagnostic, checkout = head) {
    git("switch", "--detach", checkout);
    writeFileSync(eventPath, JSON.stringify(event));
    const result = spawnSync(process.execPath, ["scripts/check-product-guide.mjs"], {
      cwd: repo, encoding: "utf8",
      env: { ...process.env, GITHUB_EVENT_NAME: name, GITHUB_SHA: head, GITHUB_EVENT_PATH: eventPath },
    });
    assert.ifError(result.error);
    const output = result.stdout + result.stderr;
    assert.equal(result.status, diagnostic ? 1 : 0, output);
    if (diagnostic) assert.match(result.stderr, diagnostic);
    return result.stdout.split("\n");
  }

  git("init", "--initial-branch=main");
  git("config", "user.name", "Docs fixture");
  git("config", "user.email", "docs@example.invalid");
  git("config", "commit.gpgSign", "false");
  for (const path of ["scripts", "website", ".github/docs-impact", "docs/specs"]) mkdirSync(join(repo, path), { recursive: true });
  cpSync(new URL("./check-product-guide.mjs", import.meta.url), join(repo, "scripts/check-product-guide.mjs"));
  write("website/index.md", guide);
  write("website/older.md", "# Older guide\n");
  write("README.md", "# Product\n");
  write("docs/specs/reference.md", "# Reference\n");
  write("go.mod", "module example.invalid/product\n");
  write("go.sum", "initial checksums\n");
  write(oldPath, rationale);
  const base = commit("base");

  const makeTestMerge = branchHead => git("commit-tree", `${branchHead}^{tree}`, "-p", base, "-p", branchHead, "-m", "PR test merge");
  function pr(head, branchHead, diagnostic, checkout) {
    return check("pull_request", head, { pull_request: { base: { sha: base }, head: { sha: branchHead } } }, diagnostic, checkout);
  }
  function queue(head, diagnostic, eventHead = head) {
    return check("merge_group", head, { merge_group: { base_sha: base, head_sha: eventHead } }, diagnostic);
  }
  return { base, commitFrom, makeTestMerge, pr, queue };
}

test("both events reject an invalid guide committed at the exact event SHA", t => {
  const { base, commitFrom, makeTestMerge, pr, queue } = fixture(t);
  const head = commitFrom(base, "invalid guide", ({ write }) => write("website/index.md", invalidGuide));
  const testMerge = makeTestMerge(head);
  for (const [event, sha, lines] of [
    ["pull_request", testMerge, pr(testMerge, head, invalidAnchor)],
    ["merge_group", head, queue(head, invalidAnchor)],
  ]) {
    assert.ok(lines.includes(`Checking ${event} guide at ${sha}, with base ${base}.`));
    assert.ok(!lines.includes(countLine));
  }
});

test("event fixtures reject mismatched commits and parents", t => {
  const { base, commitFrom, makeTestMerge, pr, queue } = fixture(t);
  const head = commitFrom(base, "readme edit", ({ write }) => write("README.md", "# Updated\n"));
  const testMerge = makeTestMerge(head);
  pr(testMerge, base, /event base and PR head as its parents/);
  pr(testMerge, head, /exact GitHub event/, head);
  queue(head, /exact GitHub event/, testMerge);
});

test("both events reject code changes with insufficient docs-impact evidence", async t => {
  const { base, commitFrom, makeTestMerge, pr, queue } = fixture(t);
  for (const [name, edit, changedPaths, shippingGo = true] of [
    ["shipping Go code alone", null, 1],
    ["unrelated README edit", ({ write }) => write("README.md", "# Updated\n"), 2],
    ["unrelated spec edit", ({ write }) => write("docs/specs/reference.md", "# Updated\n"), 2],
    ["deleted website page", ({ remove }) => remove("website/older.md"), 2],
    ["modified previously accepted decision", ({ write }) => write(oldPath, rationale + "Reused.\n"), 2],
    ["symlinked decision", ({ symlink }) => symlink("previous.md", freshPath), 2],
    ["decision in the wrong path", ({ write }) => write(".github/default.md", rationale), 2],
    ["decision with the wrong heading", ({ write }) => write(freshPath, rationale.replace("Docs impact", "Release impact")), 2],
    ["decision body with no letters", ({ write }) => write(freshPath, "# Docs impact\n\n1234 !\n"), 2],
    ["go.mod independently", ({ write }) => write("go.mod", "module example.invalid/renamed\n"), 1, false],
    ["go.sum independently", ({ write }) => write("go.sum", "changed checksums\n"), 1, false],
    [".goreleaser.yaml independently", ({ write }) => write(".goreleaser.yaml", "version: 2\n"), 1, false],
    ...["completions", "manpages", "units"].map(hook => [
      `packaged ${hook} hook independently`,
      ({ write }) => write(`scripts/${hook}.sh`, "#!/bin/sh\n"),
      1, false,
    ]),
  ]) {
    await t.test(name, () => {
      const head = commitFrom(base, name, files => {
        if (shippingGo) files.write("product.go", "package product\nconst Default = 1\n");
        edit?.(files);
      });
      const testMerge = makeTestMerge(head);
      const diagnostic = new RegExp(`changed paths ${changedPaths}, potential behavior paths 1\\. ${missingDecision.source}`);
      pr(testMerge, head, diagnostic);
      queue(head, diagnostic);
    });
  }
});

test("success reports attribute fresh decisions and guide updates to the right contribution", t => {
  const { base, commitFrom, makeTestMerge, pr, queue } = fixture(t);
  const decision = commitFrom(base, "fresh rationale", ({ write }) => {
    write("product.go", "package product\nconst Default = 1\n");
    write(freshPath, rationale);
  });
  const guideUpdate = commitFrom(decision, "behavior and guide update", ({ write }) => {
    write("product.go", "package product\nconst Default = 2\n");
    write("website/index.md", guide.replace("## Check your version", "The default is 2.\n\n## Check your version"));
  });
  const docsOnly = commitFrom(guideUpdate, "readme edit", ({ write }) => write("README.md", "# Updated\n"));
  const decisionText = `changed paths 2, potential behavior paths 1. Docs impact: accepted decision ${freshPath}. Review the rationale in the PR.`;
  const guideText = 'changed paths 2, potential behavior paths 1. Docs impact: guide update "website/index.md".';
  const noBehavior = "changed paths 1, potential behavior paths 0. Docs impact: no behavior change detected.";

  const decisionMerge = makeTestMerge(decision);
  const prLines = pr(decisionMerge, decision);
  assert.ok(prLines.includes(countLine));
  assert.ok(prLines.includes(`PR test merge ${base}..${decisionMerge}: ${decisionText}`));

  const guideOnly = commitFrom(base, "direct guide edit with code", ({ write }) => {
    write("product.go", "package product\nconst Default = 2\n");
    write("website/index.md", guide.replace("## Check your version", "The default is 2.\n\n## Check your version"));
  });
  const guideMerge = makeTestMerge(guideOnly);
  assert.ok(pr(guideMerge, guideOnly).includes(`PR test merge ${base}..${guideMerge}: ${guideText}`));

  const queueLines = queue(docsOnly);
  assert.deepEqual(queueLines.filter(line => /^(website\/index\.md|Merge group|Queue contribution)/.test(line)), [
    countLine,
    `Merge group ${base}..${docsOnly}: 4 net changed paths across 3 contributions.`,
    `Queue contribution 1/3 ${base}..${decision}: ${decisionText}`,
    `Queue contribution 2/3 ${decision}..${guideUpdate}: ${guideText}`,
    `Queue contribution 3/3 ${guideUpdate}..${docsOnly}: ${noBehavior}`,
  ]);

  const uncovered = commitFrom(docsOnly, "uncovered later contribution", ({ write }) => write("product.go", "package product\nconst Default = 3\n"));
  queue(uncovered, new RegExp(`Queue contribution 4/4 ${docsOnly}\\.\\.${uncovered}.*${missingDecision.source}`));
});

test("a fresh website Markdown page can cover a code change", t => {
  const { base, commitFrom, makeTestMerge, pr, queue } = fixture(t);
  const head = commitFrom(base, "code with new guide", ({ write }) => {
    write("product.go", "package product\nconst Default = 1\n");
    write("website/default.md", "# Default\n\nThe default is 1.\n");
  });
  const testMerge = makeTestMerge(head);
  const report = 'changed paths 2, potential behavior paths 1. Docs impact: guide update "website/default.md".';
  assert.ok(pr(testMerge, head).includes(`PR test merge ${base}..${testMerge}: ${report}`));
  assert.ok(queue(head).includes(`Queue contribution 1/1 ${base}..${head}: ${report}`));
});
