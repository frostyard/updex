# Spec: Varlink interface `org.frostyard.Updex`

This contract governs how a program without root asks the system to update its
enabled extensions. Consumers are desktop programs such as ChairLift, and
people who use `varlinkctl`
([ADR-0025](../adr/0025-serve-extension-updates-over-varlink.md)).

## Requirements

| Requirement | Without it |
| --- | --- |
| systemd 262 or later | The socket does not start. The rest of updex works. |
| Linux 6.5 or later, for `SO_PEERPIDFD` | Only root can update. Every other caller gets `PermissionDenied`. |
| polkit that accepts a `pidfd` subject: 124 or later | The same: only root can update. |

## Interface

| Item | Value |
| --- | --- |
| Socket | `/run/frostyard/org.frostyard.Updex`, mode 0666 |
| Registry link | `/run/varlink/registry/org.frostyard.Updex` |
| Units | `updex-varlink.socket`, `updex-varlink@.service` (one process per connection) |
| polkit action | `org.frostyard.Updex.update-features` |

```bash
varlinkctl introspect /run/frostyard/org.frostyard.Updex
varlinkctl call --timeout=infinity /run/frostyard/org.frostyard.Updex \
  org.frostyard.Updex.UpdateFeatures '{"allowInteractiveAuthentication":true}'
```

The full description, with every type, is
[`internal/varlinkservice/org.frostyard.Updex.varlink`](../../internal/varlinkservice/org.frostyard.Updex.varlink).
The service returns the same text to `varlinkctl introspect`.

### `UpdateFeatures`

| Parameter | Type | Required | Meaning |
| --- | --- | --- | --- |
| `allowInteractiveAuthentication` | bool | no | polkit may ask the user to authenticate. Default: false. |

The method updates every enabled feature as `updex features update` does with
no options, the refresh of the merged extensions included. The reply is
`features`, a list with one entry for each enabled feature that has at least one
transfer. A feature without transfers has no entry, so the list can be
empty although a feature is enabled. The entries have the fields of
`UpdateFeaturesResult` in the [SDK reference](sdk-api.md), with the same JSON
names. These texts differ:

- `error` of a component is a fixed text for the cause.
- `refresh_skipped` is a fixed text when an extension could not be checked.
- `next_action_message` of a component that was linked says that a reboot is
  required only when the refresh was left out or failed.

A reply without an error does not always mean that the new versions run now:

- The refresh is left out for the whole system when the running image is too old
  for an extension. Each entry then says so in `refresh_skipped`. When
  `features` is empty, only the journal says it.
- `needs_image`, `not_linked` and `held_by_rollback` mark a component that keeps
  its old version.

### Errors

| Error | Parameters | Meaning |
| --- | --- | --- |
| `org.frostyard.Updex.ActivationIncomplete` | `features`, `message` | The refresh merged the extensions, but `systemd-sysusers` failed, so accounts can be missing. No component in `features` has an `error`. A restart may help; the journal has the cause. |
| `org.frostyard.Updex.UpdateFailed` | `features`, `message` | The update failed, or a component of it did, also when the activation did not finish either. Or the refresh was left out, because an extension that it may activate could not be checked. That is also so for an extension with a minimum image version when the running image has no numeric `IMAGE_VERSION`. `features` has the results so far, and can be empty. |
| `org.frostyard.Updex.OperationInProgress` | none | Another updex operation holds the lock. No extension was changed. |
| `org.varlink.service.PermissionDenied` | none | polkit said no, the user dismissed the question, the caller could not be identified, or polkit could not be asked. The journal has the reason. |
| `io.systemd.InteractiveAuthenticationRequired` | none | The user has to authenticate, and the call did not allow the question or no authentication agent runs for the caller. |
| `org.varlink.service.InvalidParameter` | `parameter` | The call has an unknown parameter or a wrong type. |

`message` is text for people. A client decides by the error name. The texts of a
reply never contain the error of updex itself, because that can name paths and
source URLs of the system, and any local user can call. The journal has it
without the URLs, because they can contain passwords.

## Rules

- polkit MUST allow the update before updex reads from the network or writes
  anything. Only a caller with user id 0 is not asked.
- The action's defaults are `auth_admin`, and `auth_admin_keep` for an active
  local session. The package MUST NOT ship a polkit rule.
- There is one reply, when the update has ended. `more` has no effect, and a
  `oneway` call gets no reply.
- A client MUST NOT use a short time limit. `varlinkctl` stops after 45 seconds
  without `--timeout=infinity`.
- When the client closes the connection while the password question is open, the
  question is cancelled and nothing is changed.
- When the client closes the connection after the update has started, the update
  finishes. The result is in the journal and in the
  [last-run record](last-run-record.md).
- 5 minutes after the permission, a running download stops and no other one
  starts. A component that needs one has an `error`, and the reply is
  `UpdateFailed`. A link step or a refresh that has begun runs to its end, and
  the reply says how it ended: an update that needs more than 5 minutes only for
  that is not a failure.
- After the 5 minutes, updex cannot read compressed images, because it starts no
  `dump.erofs`. If the refresh would activate one, the refresh is left out, the
  reply is `UpdateFailed` and `refresh_skipped` says why. The links stay.
- systemd ends a service process, and the commands it runs, 30 minutes after
  its connection was made (`RuntimeMaxSec=`). This time includes the password
  question.
- When systemd stops the service, for that or another reason, the client loses
  its connection and gets no reply. A client MUST treat that as an unknown
  result.
- A client has 30 seconds to send a complete message, counted from the start of
  the connection or from the last reply, and 30 seconds to take a reply. Then
  the service closes the connection. The password question and the update do not
  count.
- A message longer than 64 KiB, or one that is not JSON, closes the connection.
- The protocol does not use file descriptors.
- A new optional field in a result type is a compatible change. Clients MUST
  ignore fields they do not know.

Use `journalctl -u 'updex-varlink@*'` to diagnose failures, including runtime
timeouts. systemd unloads unreferenced connection instances even if they
failed (`CollectMode=inactive-or-failed`), so they do not linger in
`systemctl --failed` and do not need `systemctl reset-failed`.

To turn the service off, run `sudo systemctl mask --now updex-varlink.socket`.

## Derived artifacts

| Artifact | Derivation |
| --- | --- |
| `internal/varlinkservice/org.frostyard.Updex.varlink` | The machine-readable form. `TestDescriptionMatchesTheResults` compares its types with the SDK result types. |
| `packaging/org.frostyard.Updex.policy` | The polkit action, pinned by `updex/varlink_packaging_contract_test.go`. |

## References

- Rationale: [ADR-0025](../adr/0025-serve-extension-updates-over-varlink.md)
- Context: [design overview](../design/overview.md#varlink-service),
  [packaging and maintainer guide](../design/packaging-and-maintainers.md#varlink-service)
