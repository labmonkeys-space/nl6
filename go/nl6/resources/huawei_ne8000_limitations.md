# Huawei NE8000 YANG-Push Limitations

The `huawei_ne8000` profile streams YANG-Push over UDP-notif when a device opts in with the `yang_push` block.
It serves NETCONF over SSH when you start nl6 with `-netconf-enable`.
It models Huawei VRP R025C00.
This page says where the simulation ends.
See the [YANG-Push reference](../../../docs/reference/yang-push-udp-notif.md) for the wire behavior.

## Subscriptions follow the IETF 127 capture, with differences

The interface subscriptions 6, 11 and 12 follow the IETF 127 capture of a real NE8000.
They carry its IDs, filter references, periods and dampening period.
A periodic interface update holds at most 50 entries per message, as the router sends it.
These things differ from the capture.

- Subscription 8 is an IETF 125 shape that the IETF 127 router does not send.
  It is kept so a collector still gets an interface counter stream.
- The offsets are fixed: subscription 6 fires 1 s after the anchor and 12 fires 2 s after it.
  The router's offsets vary, and so does its period on subscription 12.
- The four `subscription-started` go out in one burst.
  The router sends two bursts about 4.5 s apart.
- The sync `push-update` of subscription 11 goes out right after `subscription-started`, not 5 seconds later.
- The sync `push-update` of subscription 11 lists the interfaces in `if-index` order.
  The router sorts it by name.
- `patch-id` counts the change-updates of a device from 0.
  The capture has one change-update and cannot confirm the counter.
- Changes inside a dampening period are collected into one update with one edit per interface.
  The capture cannot confirm this either.
- The shipped profile has no subinterface.
  A default device therefore sends no `higher-layer-if` or `lower-layer-if`, where the router sends one of each.
- `higher-layer-if` and `lower-layer-if` are references to other interfaces.
  With paging, a port on one page can name a subinterface on another page.
  A change-update can name an interface it does not carry.
  A collector that validates each message strictly on its own rejects that, on the router as on nl6.

Only a change of `admin-status` or `oper-status` triggers a change-update.
A new `description`, for example after a topology link is added, appears in subscriptions 6 and 12 and not in subscription 11 until that interface changes state.

## Statistics cover every interface

Subscription 8 reports statistics for every interface.
A real NE8000 sends statistics for a subset.

## The YANG library

The device serves a library derived from the IETF 127 router's library (content-id `2338653103`).
Every module entry of the router's library is served.
A `deviation` or `augmented-by` reference to a module nl6 holds no source for is cut.
A collector that walks these references, such as NetCalyx v0.4.0, aborts the whole fetch on the first module it cannot get.
In `yang-library` 20 of 834 references stay, and in `modules-state` 20 of 835.
NetCalyx v0.4.0 fetched this library from all three devices of the interop run of 23 December 2026.
The content-id is nl6's own, `157030466`, a hash of the served library.
Collectors cache a library by content-id, and the served library is not the router's, so it cannot carry the router's `2338653103`.
The messages of the capture name an older library, `2300156437`.

The library lists far more modules than nl6 holds.
`get-schema` answers for the 38 modules nl6 embeds, at the revision the library lists.
They include the Huawei deviations of `ietf-interfaces`, `ietf-ip`, `ietf-yang-push` and `ietf-yang-push-revision`.
A listed deviation of an embedded module that a push uses is embedded when a source at the listed revision exists and its imports are embedded.
The others are out.
Some import Huawei native modules nl6 has no source for.
Some exist only at another revision than the library lists.
Every other listed module answers `invalid-value`.
So does a listed module asked for at another revision.

The library lists the deviation `huawei-ietf-interfaces-deviations-NE8000-F1A` for `ietf-interfaces`, and nl6 serves it.
It allows a `description` of 1 to 242 characters and a `name` of 1 to 63.
nl6 cuts neither, so a long topology link label in `description` or a long `ifDescr` in `name` breaks the served schema.
Subscription 11 sends an empty `description` on interfaces without one, as the router does.
That breaks the deviation's length rule, on the router as on nl6.
A collector that validates the update as data against the deviation rejects it.

## Fixed subscriptions

The four subscriptions are fixed, with IDs 6, 8, 11 and 12.
The period is 60 s and the anchor time is `2025-01-01T00:00:30Z`.
A collector cannot create, change or delete subscriptions over NETCONF.
nl6 serves `get`, `get-schema`, `close-session` and `kill-session`.
Every other RPC, such as `establish-subscription` or `edit-config`, gets `operation-not-supported`.
An XPath filter on `get` gets the same refusal.
NETCONF sends no notifications, because the subscriptions stream over UDP-notif.

## Beyond strict filtering

A `get` on a subscription by ID also returns its `receiver-instances`.
An unknown ID returns an empty `<data/>`.
NetCalyx reports that as a parse error.

## Fidelity and scenarios

`-fidelity` mutes all four subscriptions.
The `subscription-started` notification waits for the first unmuted activity.
A load-test scenario with protocol `yang-push` gates the device's own schedule.
A participant is silent outside the window and sends as usual inside it.
The scenario rate is ignored, and a state change outside the window is dropped.

## One burst a minute

Every device fires subscription 8 at the same wall-clock second, 6 one second later and 12 two seconds later.
A large fleet sends a synchronized burst each minute.
nl6 gives every device the same anchor, so the whole fleet bursts together.
A real fleet does only if every device is configured with one anchor.

## Other vendors

Only Huawei VRP R025C00 and later, and Cisco IOS XR 25.3.1 and later, ship YANG-Push over UDP-notif among the types nl6 models.
The Catalyst 9500 and Junos MX do not.
Cisco IOS XR is the planned next profile.
