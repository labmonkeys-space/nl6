# 6wind_vrouter NETCONF data and YANG sources

The `6wind_vrouter` NETCONF dialect (`netconf_6wnos.go`) embeds the files in `netconf/` and `yang/` unchanged.
They come from the IETF 127 hackathon captures of a 6WIND vRouter in the public repository `network-analytics/ietf-network-analytics-document-status`.
They may be redistributed under the Apache License 2.0.

## netconf/

The `<data>` content of two captured `get` replies, from `127/Hackathon/yangpush-publisher/6wind-6wnos/`:

- `get-yang-library.xml` is the `<data>` of `get-yang-library.xml`: the `yang-library` and `modules-state` with 392 `<module>` entries and content-id `0x3980436b`.
- `get-systems-capa.xml` is the `<data>` of `get-systems-capa.xml`: the `system-capabilities` with 315 `<on-change-supported>` entries.

Each file holds the bytes between `<data>` and `</data>` of the captured reply, whitespace included.
nl6 serves them verbatim, so the `<data>` content of its reply equals the capture.
Neither carries a hostname, an address or other device identity.

## yang/

The 168 modules under `modules/` of `127/Hackathon/mb-bns-test-result/netcalyx/netcalyx-yangpush-receiver/6wind-bns-netcalyx-receiver-cache-content.tar.gz`.
That archive is the cache the NetCalyx receiver filled from the real device for these subscriptions.
It holds five cache directories whose modules overlap.
Every copy of a module is identical, and the union is 168 files.
Each module is listed in the captured library at the embedded revision.
The other 37 modules of the library have no source here, and `get-schema` answers `invalid-value` for them.

## Static push data

The static JSON of the push data (the service alarms, the tracker and the interface VRF table) lives in `go/nl6/yangpush_6wind_data/`, not here, because the shipped-corpus test reads every JSON file under `resources/` as a resource part.
