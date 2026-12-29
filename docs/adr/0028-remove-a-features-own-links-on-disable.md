# 0028 — Remove a feature's own links on disable

- **Status:** Accepted
- **Date:** 2026-12-29
- **Amends:** [ADR-0017](0017-apply-the-feature-activation-rule-in-every-feature-path.md)

## Context

`features disable` without `--now` only wrote `Enabled=false`. systemd-sysext
does not read that setting: it merges what is linked in `/var/lib/extensions`.
A link left in place can cause a disabled feature's extension to merge again.

## Decision

In the default domain, `DisableFeature` without `Now` also removes the
feature's own sysext links after saving the setting. With a component or
an explicit definitions directory, it only saves the setting: that domain
cannot see every transfer that may use a link.

- A link is the feature's own when the transfer has the feature in `Features=`,
  the transfer is inactive with the feature disabled (ADR-0017), and the link's
  target is exactly the path that updex writes for one of the transfer's staged
  images.
- A relative target counts from the link's directory.
- Anything else stays, with a warning.
- Images stay, and nothing is unmerged or refreshed.
- A link that cannot be checked or removed makes the disable fail.

`DisableFeature{Now}` does not change.

## Consequences

- A disabled feature whose link was removed is not merged through that link at
  the next restart.
- Disabling a feature again in the default domain can remove a link left by
  an older release.
- A link to an image of another suite, or one that a person wrote differently,
  stays even when it leads to an image that updex downloaded.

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
