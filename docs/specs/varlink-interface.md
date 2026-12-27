# Spec: Varlink interface `org.frostyard.Updex`

This contract governs how a program without root asks the system to update its
enabled extensions, and to enable or disable a feature. Consumers are desktop
programs such as ChairLift, and people who use `varlinkctl`
([ADR-0025](../adr/0025-serve-extension-updates-over-varlink.md),
[ADR-0026](../adr/0026-enable-and-disable-features-over-varlink.md)).

## Requirements

| Requirement | Without it |
| --- | --- |
| systemd 262 or later | The socket does not start. The rest of updex works. |
| Linux 6.5 or later, for `SO_PEERPIDFD` | Only root can use the methods. Every other caller gets `PermissionDenied`. |
| polkit that accepts a `pidfd` subject: 124 or later | The same: only root can use the methods. |

## Interface

| Item | Value |
| --- | --- |
| Socket | `/run/frostyard/org.frostyard.Updex`, mode 0666 |
| Registry link | `/run/varlink/registry/org.frostyard.Updex` |
| Units | `updex-varlink.socket`, `updex-varlink@.service` (one process per connection) |
| polkit action of `UpdateFeatures` | `org.frostyard.Updex.update-features` |
| polkit action of `EnableFeature` and `DisableFeature` | `org.frostyard.Updex.change-features` |

```bash
varlinkctl introspect /run/frostyard/org.frostyard.Updex
varlinkctl call --timeout=infinity /run/frostyard/org.frostyard.Updex \
  org.frostyard.Updex.UpdateFeatures '{"allowInteractiveAuthentication":true}'
varlinkctl call --timeout=infinity /run/frostyard/org.frostyard.Updex \
  org.frostyard.Updex.EnableFeature \
  '{"feature":"docker","now":true,"allowInteractiveAuthentication":true}'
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

A reply without an error does not always mean that the new versions run now:

- The refresh is left out for the whole system when the running image is too old
  for an extension. Each entry then says so in `refresh_skipped`. When
  `features` is empty, only the journal says it.
- `needs_image`, `not_linked` and `held_by_rollback` mark a component that keeps
  its old version.

### `EnableFeature` and `DisableFeature`

| Parameter | Type | Required | Meaning |
| --- | --- | --- | --- |
| `feature` | string | yes | The name of the feature. |
| `now` | bool | no | Also download and activate the extensions, or remove them, as `--now` does. Default: false. |
| `force` | bool | no | Only `DisableFeature`: remove extensions with `now` also when they are active, as `--force` does. Default: false. |
| `allowInteractiveAuthentication` | bool | no | polkit may ask the user to authenticate. Default: false. |

The methods do what `updex features enable` and `updex features disable` do with
these options. A call is one operation with one polkit question, also with
`now`. The reply is `result`, with the fields of `FeatureActionResult` in the
[SDK reference](sdk-api.md#featureactionresult) and the same JSON names. These
texts differ:

- `error` is a fixed text for the cause of a failed installation, and absent for
  every other failure.
- `refresh_error` is a fixed text.
- `refresh_skipped`, also inside `next_action_message`, is a fixed text when an
  extension could not be checked.

`state` says what the system has after the operation: the setting that is in
effect, and for each extension the merged version, the link and the images on
the disk. updex reads it from the system when the operation has ended, also after
an error, and does not conclude it from the steps that ran. What it cannot read
is `unknown` (the setting) or named in `unconfirmed`, and a client MUST NOT claim
it. `next_action_message` says the same in words, with "could not confirm".

What a client can tell the user:

| Question | Answer |
| --- | --- |
| Was the setting saved? | Yes when `drop_in` is there. Without it, nothing was changed. |
| Does the feature have the new setting? | Yes without an error. A drop-in of the administrator that sorts after `00-updex.conf` overrides the saved setting. Then the reply is `FeatureChangeFailed`. updex checks this before it installs or removes anything, and again at the end. `state.setting` is the setting in effect, or `unknown`. |
| Is an extension installed, and does it run now? | `state.extensions`: `images` are on the disk, `link` and `linked_version` say what the next refresh or restart uses, and `running_version` is merged now. |
| Were extensions installed or removed? | `downloaded_files`, `linked_files` (images that were already on the disk and are linked now) and `removed_files`, also with an error. When an enable fails to install, the old links stay, and the images in `downloaded_files` wait for the next update. If a link that had moved could not be put back, only the journal says so. |
| Is a restart needed? | `reboot_required`, also with an error. |
| Does an extension wait for something else? | `not_linked` (it needs a newer base image, or another extension of the feature does, because they link together) and `inactive` (another feature). It lists every image that waits. Neither is an error, and a restart alone does not help. |
| Is an extension still there after `DisableFeature` with `now`? | `kept`, because another enabled feature uses it. When the link of an extension cannot be removed, the reply is `FeatureChangeFailed`, also when its images could not be removed either. `state` and `next_action_message` name what is left, and the extension can become active again, also after a restart. |

`DisableFeature` without `now` changes only the setting. Extensions that are
installed stay so; `state` says whether there are any.

### Errors

| Error | Parameters | Meaning |
| --- | --- | --- |
| `org.frostyard.Updex.ActivationIncomplete` | `features`, `message` | The refresh merged the extensions that are linked, but `systemd-sysusers` failed, so accounts can be missing. No component in `features` has an `error`. A restart may help; the journal has the cause. |
| `org.frostyard.Updex.UpdateFailed` | `features`, `message` | The update failed, or a component of it did, also when the activation did not finish either. Or the refresh was left out, because an extension that it may activate could not be checked. That is also so for an extension with a minimum image version when the running image has no numeric `IMAGE_VERSION`. `features` has the results so far, and can be empty. |
| `org.frostyard.Updex.ExtensionsActive` | none | `DisableFeature` with `now` and without `force` would remove an extension that is active, or whose state could not be read. Nothing was changed. |
| `org.frostyard.Updex.FeatureActivationIncomplete` | `result`, `message` | The setting is saved and the refresh merged the extensions that are linked, but `systemd-sysusers` failed, so accounts can be missing. An extension of the feature can still be unlinked: see `state` and `not_linked`. A restart may help; the journal has the cause. |
| `org.frostyard.Updex.FeatureChangeFailed` | `result`, `message` | Without `drop_in` in `result`, nothing was changed: the feature does not exist or is masked, the setting could not be saved, or the refresh after a removal would not be safe. With `drop_in`, the setting is saved, but it is overridden, or not everything else that the call asked for is done. |
| `org.frostyard.Updex.OperationInProgress` | none | Another updex operation holds the lock, from the service or the command line. Nothing was changed. |
| `org.varlink.service.PermissionDenied` | none | polkit said no, the user dismissed the question, the caller could not be identified, or polkit could not be asked. The journal has the reason. |
| `io.systemd.InteractiveAuthenticationRequired` | none | The user has to authenticate, and the call did not allow the question or no authentication agent runs for the caller. |
| `org.varlink.service.InvalidParameter` | `parameter` | The call has an unknown parameter or a wrong type, or `feature` is missing or cannot be a name. |

`message` is text for people. A client decides by the error name. The texts of a
reply never contain the error of updex itself, because that can name paths and
source URLs of the system, and any local user can call. The journal has it
without the URLs, because they can contain passwords.

## Rules

- polkit MUST allow the operation before updex reads from the network or writes
  anything. Only a caller with user id 0 is not asked.
- Permission for one of the two actions MUST NOT allow the other.
- The defaults of both actions are `auth_admin`, and `auth_admin_keep` for an
  active local session. The package MUST NOT ship a polkit rule.
- The methods and the command line share one lock, so only one operation runs at
  a time.
- There is one reply, when the operation has ended. `more` has no effect, and a
  `oneway` call gets no reply.
- A client MUST NOT use a short time limit. `varlinkctl` stops after 45 seconds
  without `--timeout=infinity`.
- When the client closes the connection while the password question is open, the
  question is cancelled and nothing is changed.
- When the client closes the connection after the operation has started, the
  operation finishes. The result is in the journal, and that of an update also in
  the [last-run record](last-run-record.md).
- 5 minutes after the permission, a running download stops and no other one
  starts. A component that needs one has an `error`, and the reply is
  `UpdateFailed`. A link step or a refresh that has begun runs to its end, and
  the reply says how it ended: an update that needs more than 5 minutes only for
  that is not a failure. For `EnableFeature` with `now`, the reply is then
  `FeatureChangeFailed`: the feature is enabled, and the next update installs it.
- After the 5 minutes, updex cannot read compressed images, because it starts no
  `dump.erofs`. If the refresh would activate one, the refresh is left out, the
  reply is `UpdateFailed` and `refresh_skipped` says why. The links stay.
  `EnableFeature` then has no error, as on the command line: `refresh_skipped`
  and `reboot_required` are set. `DisableFeature` refuses the removal.
- systemd ends a service process, and the commands it runs, 30 minutes after
  its connection was made (`RuntimeMaxSec=`). This time includes the password
  question.
- When systemd stops the service, for that or another reason, the client loses
  its connection and gets no reply. A client MUST treat that as an unknown
  result. The current setting of a feature does not tell whether its extensions
  were installed or removed.
- A client has 30 seconds to send a complete message, counted from the start of
  the connection or from the last reply, and 30 seconds to take a reply. Then
  the service closes the connection. The password question and the operation
  do not count.
- A message longer than 64 KiB, or one that is not JSON, closes the connection.
- The protocol does not use file descriptors.
- A new optional field in a result type is a compatible change. Clients MUST
  ignore fields they do not know.

Use `journalctl -u 'updex-varlink@*'` to diagnose failures, including runtime
timeouts. systemd unloads unreferenced connection instances even if they
failed (`CollectMode=inactive-or-failed`), so they do not linger in
`systemctl --failed` and do not need `systemctl reset-failed`.

To refuse new connections, run `sudo systemctl mask --now updex-varlink.socket`.
Masking the socket prevents new connections, but it does not stop the service
instances that already serve an accepted connection. To end those too, run
`sudo systemctl stop 'updex-varlink@*.service'` after it. The client of a stopped
instance gets no reply, so its result is unknown, and a change that was running
can be partly done.

## Derived artifacts

| Artifact | Derivation |
| --- | --- |
| `internal/varlinkservice/org.frostyard.Updex.varlink` | The machine-readable form. `TestDescriptionMatchesTheResults` compares its types with the SDK result types. |
| `packaging/org.frostyard.Updex.policy` | The polkit actions, pinned by `updex/varlink_packaging_contract_test.go`. |

## References

- Rationale: [ADR-0025](../adr/0025-serve-extension-updates-over-varlink.md),
  [ADR-0026](../adr/0026-enable-and-disable-features-over-varlink.md)
- Context: [design overview](../design/overview.md#varlink-service),
  [packaging and maintainer guide](../design/packaging-and-maintainers.md#varlink-service)
