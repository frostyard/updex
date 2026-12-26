# Spec: Varlink interface `org.frostyard.Updex`

This contract governs how a program without root asks the system to update its
enabled extensions. Consumers are desktop programs such as ChairLift, and
people who use `varlinkctl`. The service needs systemd 262 or later and polkit
([ADR-0025](../adr/0025-serve-extension-updates-over-varlink.md)).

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
| `allowInteractiveAuthentication` | bool | no | polkit may ask the user for a password. Default: false. |

The method updates every enabled feature as `updex features update` does with
no options, and it applies the new versions to the running system. The reply is
`features`, a list with one entry for each enabled feature. The entries have the
fields of `UpdateFeaturesResult` in the [SDK reference](sdk-api.md), with the
same JSON names. The list is empty when no feature is enabled.

### Errors

| Error | Parameters | Meaning |
| --- | --- | --- |
| `org.frostyard.Updex.ActivationIncomplete` | `features`, `message` | The extensions are updated and merged, but their activation did not finish. A restart finishes it. |
| `org.frostyard.Updex.UpdateFailed` | `features`, `message` | The update failed. `features` has the results so far, and can be empty. |
| `org.frostyard.Updex.OperationInProgress` | none | Another updex operation holds the lock. No extension was changed. |
| `org.varlink.service.PermissionDenied` | none | polkit said no, the user dismissed the question, the caller could not be identified, or polkit could not be asked. The journal has the reason. |
| `io.systemd.InteractiveAuthenticationRequired` | none | A password is needed, and the call did not allow the question or no authentication agent runs for the caller. |
| `org.varlink.service.InvalidParameter` | `parameter` | The call has an unknown parameter or a wrong type. |

`message` is text for people. A client decides by the error name.

## Rules

- polkit MUST allow the update before updex reads from the network or writes
  anything. Only a caller with user id 0 is not asked.
- The action's defaults are `auth_admin`, and `auth_admin_keep` for an active
  local session. The package MUST NOT ship a polkit rule.
- There is one reply, when the update has ended. `more` has no effect, and a
  `oneway` call gets no reply.
- A client MUST NOT use a short time limit. An update can take 5 minutes, and
  the time for the password comes before that. `varlinkctl` stops after 45
  seconds without `--timeout=infinity`.
- When the client closes the connection while the password question is open, the
  question is cancelled and nothing is changed.
- When the client closes the connection after the update has started, the update
  finishes. The result is in the journal and in the
  [last-run record](last-run-record.md).
- An update that takes longer than 5 minutes is cancelled and ends with
  `UpdateFailed`.
- A message longer than 64 KiB, or one that is not JSON, closes the connection.
- A new optional field in a result type is a compatible change. Clients MUST
  ignore fields they do not know.

The log is `journalctl -u 'updex-varlink@*'`. To turn the service off, run
`sudo systemctl mask --now updex-varlink.socket`.

## Derived artifacts

| Artifact | Derivation |
| --- | --- |
| `internal/varlinkservice/org.frostyard.Updex.varlink` | The machine-readable form. `TestDescriptionMatchesTheResults` compares its types with the SDK result types. |
| `packaging/org.frostyard.Updex.policy` | The polkit action, pinned by `updex/varlink_packaging_contract_test.go`. |

## References

- Rationale: [ADR-0025](../adr/0025-serve-extension-updates-over-varlink.md)
- Context: [design overview](../design/overview.md#varlink-service),
  [packaging and maintainer guide](../design/packaging-and-maintainers.md#varlink-service)
