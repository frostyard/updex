# Contributing to updex

updex is a command-line tool and Go library that installs and updates systemd
system extensions (sysext images).

## Build and test

You need Linux with the systemd tools (`systemd-analyze`), Git, Make, a C
compiler (for the race detector), `erofs-utils` 1.8.5 or newer and
[mise](https://mise.jdx.dev/),
[activated in your shell](https://mise.jdx.dev/getting-started.html). From your
clone:

```sh
mise install   # Go, Node.js and the other tools, at this project's versions
make ci        # lint, docs checks, tests, coverage and builds
```

While you work, `make build` creates `build/updex`, `make test` runs the tests
and `make fmt` formats the code. The tests do not need root.

GitHub runs more than `make ci` does locally, including a vulnerability scan, a
check of the release configuration, a preview of the product page, and checks on
the pull request's title and whether the user guide needs an update.

## Propose a change

Open a pull request and tell us:

- what changed and why;
- how you tested it;
- anything you are unsure about.

Write the title as `type(scope): summary`, for example
`fix(cli): report a missing component`. The type is one of `feat`, `fix`,
`docs`, `refactor`, `test`, `chore`, `ci`, `build`, `perf`, `style` or `revert`;
the scope is the part you changed.

A check on GitHub asks for one more thing when you change Go code outside the
tests (even a comment), dependencies or packaging: update the user guide in
[`website/index.md`](website/index.md), or explain why it needs no update in a
new file such as `.github/docs-impact/my-change.md` (heading `# Docs impact`, a
blank line, then the reason). If you change how updex behaves, also add a
release note as [`changelog.d/`](changelog.d/README.md) describes. Maintainers take care of review levels, labels and internal records.

[How we work at Frostyard](https://github.com/frostyard/core/blob/main/CONTRIBUTING.md)
explains who decides, what review a change needs, and what to expect.

## Security problems

Do not open a public issue. Report them privately, as described in
[SECURITY.md](SECURITY.md).
