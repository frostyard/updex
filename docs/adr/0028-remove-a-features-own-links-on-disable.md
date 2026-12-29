# 0028 — Remove a feature's own links on disable

- **Status:** Accepted
- **Date:** 2026-12-29
- **Amends:** [ADR-0017](0017-apply-the-feature-activation-rule-in-every-feature-path.md)

## Context

`features disable` without `--now` only wrote `Enabled=false`. systemd-sysext
does not read that setting: it merges what is linked in `/var/lib/extensions`.
So the extension of a disabled feature was merged again at every restart.

## Decision

`DisableFeature` without `Now` also removes the feature's own sysext links,
after it has saved the setting.

- A link is the feature's own when the transfer has the feature in `Features=`,
  no other enabled feature activates it (ADR-0017), and the link's target is
  exactly the path that updex writes for one of the transfer's staged images.
- A relative target counts from the link's directory.
- Anything else stays, with a warning.
- Images stay, and nothing is unmerged or refreshed.
- A link that cannot be checked or removed makes the disable fail.

`DisableFeature{Now}` does not change.

## Consequences

- A disabled feature whose link was removed is not merged through that link at
  the next restart.
- A feature that was disabled before this change keeps its link until someone
  disables it again. Nothing cleans it up automatically.
- A link to an image of another suite, or one that a person wrote differently,
  stays even when it leads to an image that updex downloaded.
- `features enable` alone does not bring the link back; the next update does,
  unless a rollback record holds the feature.

## Alternatives considered

- **Clean up in `features update` or at boot:** it would remove links that nobody
  asked to remove in that run.
- **Resolve links to find more of updex's own:** the cases grow without end, and
  a wrong answer removes a person's link.

## References

- Shapes: [design/overview.md](../design/overview.md#enabledisable-feature),
  [specs/cli-reference.md](../specs/cli-reference.md#disable-without---now),
  [specs/sdk-api.md](../specs/sdk-api.md#enablefeature--disablefeature)
- Builds on: [ADR-0017](0017-apply-the-feature-activation-rule-in-every-feature-path.md)
