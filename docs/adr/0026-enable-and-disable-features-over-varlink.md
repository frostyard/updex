# 0026 — Enable and disable features over Varlink

- **Status:** Accepted
- **Date:** 2026-12-27
- **Amends:** [ADR-0025](0025-serve-extension-updates-over-varlink.md)

## Context

ADR-0025 gives `org.frostyard.Updex` one method, `UpdateFeatures`, that takes no
feature name and no option. It rejects methods to enable and disable a feature,
because an update of what is already enabled needs none of them.

ChairLift also turns features on and off. For that it still needs its own root
helper and its own polkit policy, which ADR-0025 wants to make unnecessary.
Turning a feature on is a larger permission than updating: it chooses which
extensions the system runs.

The SDK result of an enable or a disable is made for a person at a command line.
It has advice and statements about what is installed and merged, and it does not
list what was done before a failure.

## Decision

The interface gets two methods, `EnableFeature` and `DisableFeature`. They run
the SDK methods of the same name, as the command line does. Everything
that ADR-0025 decides about the service stays and applies to them, except the
sentence that there is one method without names and options. The contract is
[specs/varlink-interface.md](../specs/varlink-interface.md).

- **Their own polkit action,** `org.frostyard.Updex.change-features`, with the
  same defaults as the one for updates. An administrator can allow updates and
  not this. The two methods share it: who may turn a feature on may turn it off.
- **One call, one question.** `now` downloads or removes the extensions in the
  same call, so the user enters a password once for all of it.
- **The options are `now` and, to disable, `force`.** The caller cannot choose a
  definition directory, a component, a dry run or a refresh that is left out. A
  parameter that a method does not have is refused.
- **The reply says what was done and what failed, and nothing else.** The SDK
  notes each step when it ends (`FeatureSteps`). The reply has no advice, no
  statement about a restart, and none about what is merged. systemd can leave out
  an extension in a refresh that succeeds, so the steps do not tell that.
- **A failed step is an error, and the error has the steps.** The setting is saved
  before anything else, so an operation can fail with a part of it done. An
  extension link that could not be removed is a failed step too, although the
  command line only warns about it. `ExtensionsActive` has its own name, because a
  client can offer `force` then.
- **The refusals of the SDK become errors that `errors.Is` finds,** so the service
  does not read texts. The command line and its JSON do not change.

## Consequences

- A program without root can enable and disable features, and needs no root helper
  for it.
- A client that wants to show what is merged or linked, or which setting is in
  effect, has to find that out itself.
- A caller with permission can install every extension that the system's
  definitions name, but no other: the method takes a name, never a source.
- An administrator who has allowed `update-features` has not allowed the new
  methods.
- A client that loses the connection does not know the result, and must say so.
- The field names of `FeatureSteps` are also a Varlink contract. The test that
  compares the types covers them.

## Alternatives considered

- **The action of the update for all methods:** an administrator could not allow
  updates alone.
- **One action for each method:** nobody needs to allow only one of them, and a
  user who turns a feature on and off again would be asked twice.
- **One method with a flag for on or off:** the options differ, and `force` has
  no meaning when a feature is enabled.
- **Success for a partly finished operation, with a field for the failure:** a
  client that does not read the field would show a success. `UpdateFeatures`
  uses errors for this too.
- **The SDK result as the reply, or a report of what the system has afterwards:**
  both make statements about merged extensions, links and restarts that do not
  follow from the steps, and each of them can be wrong on some system.
- **Enable and then `UpdateFeatures`:** two actions mean two password questions,
  and the update would touch every other feature.

## References

- Shapes: [specs/varlink-interface.md](../specs/varlink-interface.md),
  [specs/sdk-api.md](../specs/sdk-api.md#enablefeature--disablefeature),
  [design/overview.md](../design/overview.md#varlink-service)
- Amends: [ADR-0025](0025-serve-extension-updates-over-varlink.md) (the one
  method, and the rejected alternative "More methods")
