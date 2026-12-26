# 0025 — Serve extension updates over Varlink

- **Status:** Accepted
- **Date:** 2026-12-26

## Context

A desktop program such as ChairLift runs as a normal user, and an update of
the enabled extensions needs root. ChairLift starts a helper of its own as root
through `pkexec`. The helper calls the updex SDK and passes the result back as
output text and an exit status. Every other program that wants the same needs
its own root helper and its own polkit policy.

systemd offers this kind of operation over Varlink: a socket that every user
may open, one service process for each connection, and a polkit question before
anything happens. `systemd-sysext.socket`, `systemd-sysext@.service` and the
interface `io.systemd.sysext` are the closest example.

systemd 262 also has a Varlink interface for `systemd-sysupdate`. At 262 it
lists and checks; it does not install.

## Decision

updex serves the Varlink interface `org.frostyard.Updex` with one method,
`UpdateFeatures`. It does what `UpdateFeatures` in the SDK does with its
default options, the refresh included, but it fails when it cannot decide
whether to refresh. It takes no feature names, paths or
update options. The contract is
[specs/varlink-interface.md](../specs/varlink-interface.md).

- **updex owns it.** The operation, its lock and its result types are here, so
  every client gets the same behavior and none needs root code of its own.
- **One process per connection.** `updex-varlink.socket` has `Accept=yes`.
  systemd starts `updex-varlink@.service` for a connection, and the process
  ends with it. `MaxConnectionsPerSource=16` limits each user.
- **systemd 262 and later.** The socket starts only there, by a condition in its
  unit. The package has no dependency on that version, because the rest of
  updex keeps its own requirements.
- **polkit decides first.** Before updex reads from the network or writes
  anything, it asks polkit about the action
  `org.frostyard.Updex.update-features`. The caller is the pidfd that
  `SO_PEERPIDFD` returns and the user id from `SO_PEERCRED`, never a bare
  process id, because another process can get that id. Root is not asked, as in
  systemd. If the caller cannot be identified or polkit cannot be asked, the
  answer is no. updex ships no polkit rule that skips the password.
- **A started update finishes.** A client that leaves while the password
  question is open cancels the question. After permission the connection no
  longer matters. After 5 minutes the update downloads nothing more. A refresh
  that has begun is not stopped, because half a refresh is worse than a slow
  one, and the reply says how it ended.
- **systemd ends a service that hangs.** `RuntimeMaxSec=30min` is the last
  resort. The client then loses its connection.
- **Replies have fixed error texts.** An SDK error can name paths and source
  URLs, and every local user can call. The journal has the error without the
  URLs, because they can contain passwords.
- **No mount namespace.** The service has only the options in
  `systemd.RefreshSandboxDirectives`. With `ProtectSystem=` or `PrivateTmp=`,
  the extensions would be merged for the service alone.
- **The package turns the socket on** with a link in
  `/usr/lib/systemd/system/sockets.target.wants`, as systemd does for its own
  sockets. The socket has no `[Install]` section, so presets do not apply to
  it. The deb, rpm and apk packages depend on polkit.

The service can go when systemd's own update interface can install and apply
the features that updex manages.

## Consequences

- Any program can request an update without root code of its own, and
  `varlinkctl` can do the same from a shell.
- Every local user can start a root process that parses their messages. The
  server therefore accepts one small message at a time (64 KiB), refuses
  unknown parameters, and drops a client that sends no complete call or does not
  take its reply for 30 seconds. An open password question ends with the
  30 minutes of the service. The limits are 16 connections for each user and 64
  in total (the default of `MaxConnections=`).
- If the 30 minutes end during a refresh, the activation can stay unfinished.
  The time for the password counts too.
- Callers other than root need Linux 6.5 (`SO_PEERPIDFD`) and polkit 124 (pidfd
  subjects). With older ones they are refused.
- A root program that forwards other people's connections to the socket acts as
  root, and polkit is not asked about them.
- polkit keeps a permission for the calling process. A program that stays open
  is not asked again for a few minutes; each new `varlinkctl` process is.
- The update takes the same lock as every other updex operation. A second
  update, or one during `updex-update.service`, changes nothing and gets
  `OperationInProgress`.
- The field names of `UpdateFeaturesResult` are now also a Varlink contract. A
  test compares them with the interface description.
- polkit becomes a dependency of the package, also on systems without a
  desktop.
- updex has its own small Varlink server to maintain.

## Alternatives considered

- **ChairLift owns the service:** each other client would need another one, and
  the result types would be copied between repositories.
- **Keep `pkexec` and a helper:** each client ships code that runs as root, and
  the result is output text and an exit status instead of a typed reply.
- **D-Bus instead of Varlink:** it needs a bus name, a bus policy and a service
  that manages its own lifetime. systemd's sysext interface uses Varlink.
- **`github.com/varlink/go` as the server:** release v0.4.0 serves a listening
  socket, not a connection that systemd has already accepted. Its handler for
  single messages is public, but the read loop, the message limit and the
  access to the peer would still be updex code.
- **More methods (enable, disable, options):** each one adds something that a
  user can ask root to do, and an update of what is already enabled needs none
  of them.
- **A preset in the image instead of the link:** each image would have to turn
  on a socket that does nothing until somebody connects.

## References

- Shapes: [specs/varlink-interface.md](../specs/varlink-interface.md),
  [design/overview.md](../design/overview.md#varlink-service),
  [design/packaging-and-maintainers.md](../design/packaging-and-maintainers.md#varlink-service)
- Builds on: [ADR-0016](0016-automatic-sysext-updates-apply-at-next-boot.md)
  (the operation lock),
  [ADR-0019](0019-apply-merged-sysusers-and-tmpfiles-on-a-live-refresh.md)
  (the live refresh),
  [ADR-0021](0021-link-the-running-suites-images-at-boot-after-a-suite-switch.md)
  (hardening of a service that refreshes)
