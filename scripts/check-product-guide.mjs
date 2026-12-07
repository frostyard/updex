import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const guidePath = "website/index.md";
const decisionPath = /^\.github\/docs-impact\/[a-z0-9]+(?:-[a-z0-9]+)*\.md$/;
const sha = /^[a-f0-9]{40}$/;
const root = fileURLToPath(new URL("../", import.meta.url));
const git = (...args) => execFileSync("git", ["--no-replace-objects", ...args], {
  cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"],
});

export function checkGuide(markdown) {
  const fenced = /^ {0,3}((\x60|~)\2{2,})([^\n]*)\n([\s\S]*?)^ {0,3}\1\2*[ \t]*$/gm;
  const prose = markdown.replace(fenced, "");
  const headings = [...prose.matchAll(/^## (.+)$/gm)].map(match => match[1]);
  const requiredHeadings = [
    "Check your version", "Everyday commands", "Automatic updates",
    "Roll back an extension", "Stop updates or remove", "Install Updex on another system",
    "Catalogs", "Reference", "Troubleshooting", "See also", "Sources",
  ];
  for (const heading of requiredHeadings) {
    if (headings.filter(title => title === heading).length !== 1) {
      throw new Error(`${guidePath}: keep the “${heading}” anchor.`);
    }
  }

  const text = prose.replace(/\s+/g, " ");
  const requiredFacts = [
    "updex features rollback", "sudo updex daemon enable", "sudo updex --dry-run daemon enable",
    "updex-update.timer", "--no-refresh", "updex-suite-switch.service", "systemd older than 258",
    "keep the newest one of each other suite", "AllowUnsigned", "/etc/updex/catalogs.d/",
    "PENDING REBOOT:", "From v2.2.0", "specifier %w is empty: os-release has no VERSION_ID",
  ];
  for (const fact of requiredFacts) {
    if (!text.includes(fact)) {
      throw new Error(`${guidePath}: keep the documented Updex behavior ${JSON.stringify(fact)}.`);
    }
  }
  if (!markdown.includes("Extension docker (version 5+29.9.1-1~debian.13~trixie) is active. Removing requires --force and a reboot to take effect.")) {
    throw new Error(`${guidePath}: keep the exact refusal shown when removing an active extension without --force.`);
  }

  const install = markdown.match(/^## Install Updex on another system\n([\s\S]*?)(?=^## )/m)[1];
  const shellFence = /^(?:ash|bash|console|csh|dash|fish|ksh|posix|sh|shell|shell-session|shellscript|tcsh|terminal|zsh)(?:\s|$)/i;
  // An alternate code label cannot hide an additional apt install command.
  const aptInstall = /^\s*(?:[$#]\s+)?(?:sudo\s+)?apt(?:-get)?\s+[^\n]*\binstall\b/m;
  const commands = [...install.matchAll(fenced)]
    .flatMap(([, , , info, body]) => {
      const code = body.replace(/[ \t]*\\\n[ \t]*/g, " ").trim();
      if (info.trim() && !shellFence.test(info.trim()) && !aptInstall.test(code)) return [];
      return code.split("\n").map(line => line.trim()).filter(Boolean);
    });
  // This is the verified historical example. The site selects release metadata
  // independently of this example.
  const tag = "v2.4.1";
  const pkg = "frostyard-updex_2.4.1_amd64.deb";
  const repo = "frostyard/updex";
  const expected = [
    `gh release download ${tag} --repo ${repo} --pattern '${pkg}' --pattern checksums.txt`,
    "sha256sum --ignore-missing --check checksums.txt",
    `gh attestation verify ${pkg} --repo ${repo}`,
    `sudo apt install ./${pkg}`,
    "updex --version",
  ];
  if (commands.length !== expected.length || commands.some((command, index) => command !== expected[index])) {
    throw new Error(`${guidePath}: keep download, checksum, attestation, install and version commands in order for ${tag}.`);
  }
  const installProse = install.replace(fenced, "");
  const releaseUrl = `https://github.com/${repo}/releases/tag/${tag}`;
  if (!installProse.includes(`](${releaseUrl})`)) {
    throw new Error(`${guidePath}: restore the install release link to ${releaseUrl}.`);
  }
  for (const text of [
    "checksum says `OK`", "attestation passes", "`updex --version` should show `2.4.1`",
  ]) {
    if (!installProse.includes(text)) {
      throw new Error(`${guidePath}: restore the install evidence or success indicator ${JSON.stringify(text)}.`);
    }
  }
  const versions = [...install.matchAll(/\bv?(\d+\.\d+\.\d+)\b/g)].map(([, version]) => version);
  const packages = install.match(/[\w.+~-]+\.deb\b/g) ?? [];
  if (versions.some(version => version !== tag.slice(1)) || packages.some(name => name !== pkg)) {
    throw new Error(`${guidePath}: keep the install example consistent with ${tag} and ${pkg}.`);
  }

  const sources = prose.split(/^## Sources\n/m)[1];
  const requiredCitations = [
    [repo, "28f1b87e4102cb3654af51e268d60f49205203d6", [
      "docs/specs/cli-reference.md", "docs/specs/last-run-record.md",
    ]],
    [repo, "7aea0816be5745d285945eca03ed872661cc2b88", [
      "README.md", "docs/specs/cli-reference.md", "docs/specs/config-reference.md", "docs/design/overview.md",
      "docs/adr/0021-link-the-running-suites-images-at-boot-after-a-suite-switch.md",
      "docs/adr/0022-retry-a-failed-suite-switch-run-at-boot.md",
    ]],
    [repo, "2b2def7e81b861e4465ef8f5e180693ed6acd1fc", [
      "README.md", "docs/design/overview.md", "docs/specs/last-run-record.md",
      "docs/adr/0007-daemon-stages-never-activates.md", "docs/adr/0014-local-catalog-signature-policy.md",
      "docs/adr/0015-detect-merged-sysexts-from-hierarchy-metadata.md",
      "docs/adr/0016-automatic-sysext-updates-apply-at-next-boot.md",
      "cmd/updex/features.go", "cmd/updex/features_run.go", "cmd/updex/daemon.go",
      "cmd/updex/catalog.go", "updex/features.go", "updex/install.go",
      "updex/rollback.go", "updex/daemon.go", "updex/catalog.go",
    ]],
    ["frostyard/snosi", "b2858ca0222814c395cf8248db98f3e096d57dc9", [
      "mkosi.images/base/mkosi.conf",
      "mkosi.images/base/mkosi.extra/usr/lib/sysupdate.docker.d/docker.feature",
      "docs/design/sysexts.md",
    ]],
    ["frostyard/snosi", "26aa1de41fd08299a9e0422d42a73f9822d7c799", [
      "mkosi.images/base/mkosi.extra/usr/lib/systemd/system-preset/05-updex.preset",
    ]],
  ];
  for (const [sourceRepo, commit, paths] of requiredCitations) {
    for (const path of paths) {
      const citation = `https://github.com/${sourceRepo}/blob/${commit}/${path}`;
      if (!sources.includes(`](${citation})`)) {
        throw new Error(`${guidePath}: restore this immutable citation in Sources: ${citation}.`);
      }
    }
  }
  return {
    anchors: requiredHeadings.length,
    facts: requiredFacts.length + 1,
    citations: requiredCitations.reduce((count, [, , paths]) => count + paths.length, 0),
    installCommands: expected.length,
  };
}

function reportGuide(markdown) {
  const { anchors, facts, citations, installCommands } = checkGuide(markdown);
  console.log(`${guidePath}: checked ${anchors} anchors, ${facts} facts, ${citations} citations and ${installCommands} install commands.`);
}

// Shipping Go code, dependencies and package generation can affect public behavior.
// Review establishes whether the guide actually needs a change.
function mayAffectPublicBehavior(path) {
  return path === "go.mod" || path === "go.sum" ||
    path === ".goreleaser.yaml" ||
    ["scripts/completions.sh", "scripts/manpages.sh", "scripts/units.sh"].includes(path) ||
    (path.endsWith(".go") && !path.endsWith("_test.go") && !path.startsWith("tests/"));
}

function changedPaths(base, head) {
  // Treat renames as a deletion and addition, so the old and new paths count.
  const fields = git("diff", "--name-status", "--no-renames", "-z", base, head, "--").split("\0");
  const changes = [];
  for (let i = 0; i + 1 < fields.length; i += 2) {
    changes.push({ status: fields[i], path: fields[i + 1] });
  }
  return changes;
}

function checkImpact(base, head, attribution) {
  const changes = changedPaths(base, head);
  const behaviorPaths = changes.filter(({ path }) => mayAffectPublicBehavior(path));
  const scope = `${attribution} ${base}..${head}: changed paths ${changes.length}, potential behavior paths ${behaviorPaths.length}`;
  if (behaviorPaths.length === 0) {
    console.log(`${scope}. Docs impact: no behavior change detected.`);
    return;
  }
  const guide = changes.find(({ status, path }) =>
    (status === "A" || status === "M") && path.startsWith("website/") && path.endsWith(".md"));
  if (guide) {
    console.log(`${scope}. Docs impact: guide update ${JSON.stringify(guide.path)}.`);
    return;
  }

  for (const { status, path } of changes) {
    if (status !== "A" || !decisionPath.test(path)) continue;
    const entry = git("ls-tree", head, "--", path);
    if (!entry.startsWith("100644 blob ")) continue;
    const text = git("show", `${head}:${path}`).trim();
    if (text.startsWith("# Docs impact\n\n") && /\p{L}/u.test(text.slice("# Docs impact\n\n".length))) {
      console.log(`${scope}. Docs impact: accepted decision ${path}. Review the rationale in the PR.`);
      return;
    }
  }
  throw new Error(`${scope}. Update the affected website guide or add a reason in .github/docs-impact/<change>.md (see AGENTS.md).`);
}

function eventRange(env) {
  const head = env.GITHUB_SHA;
  const event = JSON.parse(readFileSync(env.GITHUB_EVENT_PATH, "utf8"));
  const pr = env.GITHUB_EVENT_NAME === "pull_request";
  const base = pr ? event.pull_request?.base?.sha : event.merge_group?.base_sha;
  const eventHead = pr ? event.pull_request?.head?.sha : event.merge_group?.head_sha;
  if (![base, head, eventHead].every(commit => typeof commit === "string" && sha.test(commit)) ||
      base === head || (!pr && head !== eventHead) || git("rev-parse", "HEAD").trim() !== head) {
    throw new Error("Docs impact requires the exact GitHub event base and checked-out test merge or queue commit.");
  }
  return { base, head, eventHead, pr };
}

export function checkEvent(env) {
  const { base, head, eventHead, pr } = eventRange(env);
  console.log(`Checking ${env.GITHUB_EVENT_NAME} guide at ${head}, with base ${base}.`);
  reportGuide(git("show", `${head}:${guidePath}`));
  if (pr) {
    if (git("rev-list", "--parents", "-1", head).trim() !== `${head} ${base} ${eventHead}`) {
      throw new Error("The test merge commit must have the event base and PR head as its parents.");
    }
    checkImpact(base, head, "PR test merge");
    return;
  }

  // On Updex's squash merge queue each contribution is a first-parent commit.
  // Check each delta so a neighboring PR's docs or rationale cannot cover it.
  const commits = git("rev-list", "--first-parent", "--reverse", `${base}..${head}`).trim().split("\n");
  if (!commits.every(commit => sha.test(commit)) || git("rev-parse", `${commits[0]}^1`).trim() !== base) {
    throw new Error("The merge group does not have the event base on its first-parent chain.");
  }
  console.log(`Merge group ${base}..${head}: ${changedPaths(base, head).length} net changed paths across ${commits.length} contributions.`);
  let parent = base;
  for (const [index, commit] of commits.entries()) {
    checkImpact(parent, commit, `Queue contribution ${index + 1}/${commits.length}`);
    parent = commit;
  }
}

if (import.meta.main) {
  try {
    if (process.argv[2] !== "--local" && ["pull_request", "merge_group"].includes(process.env.GITHUB_EVENT_NAME)) {
      checkEvent(process.env);
    } else {
      reportGuide(readFileSync(new URL(`../${guidePath}`, import.meta.url), "utf8"));
    }
  } catch (error) {
    console.error(`Product guide: ${JSON.stringify(error.message)}`);
    process.exitCode = 1;
  }
}
