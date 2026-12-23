# huawei_ne8000 NETCONF data and YANG sources

The `huawei_ne8000` VRP NETCONF dialect (`netconf_vrp.go`, `yangpush_modules.go`) embeds the files in `netconf/` and `yang/` unchanged.
It derives the library it serves from `netconf/get-yang-library.xml` in code.
The captures come from the public repository `network-analytics/ietf-network-analytics-document-status`.
Those may be redistributed under the Apache License 2.0.
The capture owner's permission covers the Huawei YANG modules as well as the captures.

## netconf/

`get-yang-library.xml` is the `<data>` content of the captured `get` reply `127/Hackathon/yangpush-publisher/huawei-vrp-ip/nc-get-reply/get-yang-library.xml`, at commit `d8bcf2e6`.
The captured reply has SHA-256 `268903ebf72d5a531e27738c1279b99df1d82001574f6ce73d5879034f347d33`.
It holds the `yang-library` with two module sets, `config-module` and `state-module`, and the `modules-state`, with content-id `2338653103`.
The file holds the bytes between `<data>` and `</data>` of the captured reply, whitespace included.
nl6 does not serve it unchanged.
Every module entry of the router's library is served.
A `deviation` or `augmented-by` reference to a module nl6 holds no source for is cut.
A collector that walks these references, such as NetCalyx v0.4.0, aborts the whole fetch on the first module it cannot get.
In `yang-library` 20 of 834 references stay, and in `modules-state` 20 of 835.
The content-id is nl6's own, `157030466`, a hash of the served library.
Collectors cache a library by content-id, and the served library is not the router's, so it cannot carry the router's `2338653103`.
It carries no hostname, address or user name.

## yang/

Each file is named `<name>@<revision>.yang`, carries that revision in its own `revision` statement, and is listed in the library at that revision.
`get-schema` answers `invalid-value` for every other module the library lists.

Eight files come from the NetCalyx receiver cache of the IETF 127 ALIVE test, under `modules/` of `127/Hackathon/mb-alive-test-result/netcalyx/netcalyx-yangpush-receiver/alive-netcalyx-receiver-cache-content.tar.gz`.
The NetGauze caches of the same test hold identical copies.
The four Huawei deviations carry Huawei's copyright notice.

- `huawei-ietf-interfaces-deviations-NE8000-F1A@2026-02-24.yang`, the deviation the library lists for `ietf-interfaces`.
- `huawei-ietf-ip-deviations-NE8000-F1A@2026-02-24.yang`, the deviation the library lists for `ietf-ip`.
- `huawei-ietf-yang-push-deviations-NE8000-F1A@2025-02-24.yang`, the deviation the library lists for `ietf-yang-push`.
- `huawei-ietf-yang-push-revision-deviations-NE8000-F1A@2025-02-24.yang`, the deviation the library lists for `ietf-yang-push-revision`.
- `ietf-udp-client@2025-06-10.yang`
- `ietf-udp-notif-transport@2025-06-04.yang`
- `ietf-yp-notification@2025-06-04.yang`
- `ietf-yp-observation@2025-06-04.yang`

The other 30 files were embedded before nl6 served this library, and the library lists each at the embedded revision.
Their source was recorded per set, not per file.
28 come from the IETF 123 hackathon capture of an NE router under `123/Hackathon/`, or from the IETF archive.
`ietf-yang-push-revision@2025-08-29.yang` is the copy NetGauze bundles.
`iana-if-type@2017-01-19.yang` is the IANA module at the revision the library lists.
Its source file was not recorded.

Every module an embedded module imports is embedded.
The library lists far more modules than these, most of them `huawei-*`.
They are not embedded, because no simulated subscription needs them.

A Huawei deviation the library lists for an embedded module that a push uses is embedded when the cache holds it at the listed revision and every module it imports is embedded.
Those modules are `ietf-interfaces`, `ietf-ip`, `ietf-subscribed-notifications`, `ietf-yang-push`, `ietf-yang-push-revision`, `ietf-distributed-notif` and `ietf-udp-notif-transport`.
Three such deviations are out.
`huawei-ietf-subscribed-notifications-deviations-NE8000-F1A` imports the Huawei native modules `huawei-ifm` and `huawei-network-instance`, which nl6 has no source for.
The cache holds the deviations of `ietf-distributed-notif` and `ietf-udp-notif-transport` only at `2025-02-24`, and the library lists them at `2026-02-24`.
The deviations of the other embedded modules, such as `ietf-keystore` or `ietf-yang-library`, are out, because no push uses those modules.
