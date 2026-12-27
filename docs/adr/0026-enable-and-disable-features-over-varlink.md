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

The SDK reported whether a restart is needed only in `NextActionMessage`, a text
for people, and its refusals only as error texts.

## Decision

The interface gets two methods, `EnableFeature` and `DisableFeature`. They do
what the methods of the same name in the SDK and the command line do. Everything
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
- **An error carries the result.** The setting is saved before anything else, so
  an operation can fail with a part of it done. `drop_in` in the result says
  whether the setting was saved, and the other fields say what else was done.
  `ExtensionsActive` has its own name, because a client can offer `force` then.
- **Success means that it is so.** A saved setting that a drop-in of the
  administrator overrides, and an extension link that could not be removed, are
  errors. The SDK decides this, so the command line reports the same.
- **The reply says what is there.** After the last step, also after a failure, the
  SDK reads the setting in effect, the merged versions, the links and the images
  from the system (`state`). Every statement about the system comes from that, in
  one place, and never from the steps that ran. What cannot be read is called
  not confirmed. The fixed text of an error says only what failed.
- **The SDK says whether a restart is needed.** `FeatureActionResult` gets
  `RebootRequired`, also in the JSON of the command line, so no client has to
  read a text for people. The refusals become errors that `errors.Is` finds.

## Consequences

- A program without root can manage features completely, and needs no root helper
  for it.
- A caller with permission can install every extension that the system's
  definitions name, but no other: the method takes a name, never a source.
- An administrator who has allowed `update-features` has not allowed the new
  methods.
- A client that loses the connection can read the setting, but that does not
  tell whether the extensions were installed or removed. It must say that the
  result is unknown.
- The command line prints the same state, so its sentences after enable and
  disable are longer than before.
- The field names of `FeatureActionResult` are now also a Varlink contract. The
  test that compares the types covers them.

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
- **Texts for each path through the operation:** the first version did this. For
  some combinations a text claimed an extension that was not there, or left out a
  link that was.
- **Enable and then `UpdateFeatures`:** two actions mean two password questions,
  and the update would touch every other feature.

## References

- Shapes: [specs/varlink-interface.md](../specs/varlink-interface.md),
  [specs/sdk-api.md](../specs/sdk-api.md#enablefeature--disablefeature),
  [design/overview.md](../design/overview.md#varlink-service)
- Amends: [ADR-0025](0025-serve-extension-updates-over-varlink.md) (the one
  method, and the rejected alternative "More methods")
