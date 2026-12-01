---
sidebar_label: "Troubleshooting"
description: "Recover from common bring-up failures such as permission errors, port conflicts, a missing TUN module and file descriptor limits."
---

# Troubleshoot the simulator

Common failures during bring-up and how to recover.
Flow-export-specific issues live on their own page, [Export flows: troubleshooting](flow-export.md#flow-troubleshooting), because they cross into collector-side `rp_filter` and FORWARD-chain territory.

## Common issues

### Permission denied
The simulator creates TUN interfaces and manages the `nl6sim` network namespace; both require privileges.
Run with `sudo` or use a container that grants `CAP_NET_ADMIN`, `CAP_SYS_ADMIN` and access to `/dev/net/tun`.
`CAP_SYS_ADMIN` lets the simulator enter the `nl6sim` namespace with `setns`.
See [Docker](../getting-started/docker.md).

### The simulator exits with "create network namespace"
The simulator could not create the `nl6sim` namespace or its veth pair, and it stops instead of running without them.
Under Docker on a host with AppArmor, the log line ends in `mount --make-shared /var/run/netns failed: Permission denied`.
Add `security_opt: [apparmor=unconfined]` to the service, or `--security-opt apparmor=unconfined` to `docker run`.
See [Network namespace](network-namespace.md#run-in-docker-apparmor).
On bare metal, run the simulator with `sudo`.
When the log line contains `remove leftover namespace`, an earlier run left `nl6sim` behind.
Remove it with `sudo ip netns delete nl6sim`, or reboot the host.
To run in the root namespace on purpose, pass `-no-namespace`.

### Port conflicts
Something else is listening on `:8080` (the default control plane).
Pick an alternative with [`-port`](../reference/cli-flags.md#core-flags), e.g. `-port 9090`.

### Privileged SNMP port
Port `161` requires root or `CAP_NET_BIND_SERVICE`.
If you can't grant either, run the simulator on a non-privileged port:

```bash
sudo ./nl6 -auto-start-ip 192.168.100.1 -auto-count 5 -snmp-port 1161
```

Then query it with `snmpwalk -v2c -c public -p 1161 …`.

### TUN module missing

```bash
sudo modprobe tun
```

If `modprobe` fails the host kernel may be missing TUN support entirely (some minimal cloud images).
Switch kernels or use a container host.

### High resource usage / file descriptors
Each device opens several sockets, so large fleets need a high `nofile`.
The Go runtime nl6 is built on raises the soft limit to the **hard** limit at startup, so this is usually handled automatically.
If you still hit `too many open files`, the *hard* limit is capped (restrictive container or a hand-written systemd unit with `LimitNOFILE=…:1024`; the packaged unit sets `LimitNOFILE=1048576`).
Raise it:

```bash
ulimit -Hn 1048576          # current shell; nl6 then lifts the soft limit to it
# persistent: raise LimitNOFILE on the systemd unit, or nofile in
# /etc/security/limits.conf
```

Keep the `nl6sim` namespace enabled (default); running in the root namespace with `-no-namespace` at scale drags `systemd-networkd` into every interface change.
See [Scaling](scaling.md).

## Debug commands

```bash
# Check TUN interfaces (named sim<N>; they live inside the nl6sim namespace)
sudo ip netns exec nl6sim ip addr | grep sim
ip addr show | grep sim                       # only with -no-namespace

# Verify device sockets (adjust port if using -snmp-port). The sockets are
# bound inside nl6sim, so a plain `ss` on the host shows none of them.
sudo ip netns exec nl6sim ss -tulpn | grep -E "(161|1161|22)"

# Monitor system resources
htop
```

## Log files

- **Application logs** go to stdout / stderr. Redirect with shell plumbing when daemonising.
- **System logs** are in `journalctl -u <service-name>` when run under systemd.

## When the namespace is stuck

If the simulator dies without cleaning up (e.g. `kill -9`), the `nl6sim` namespace and `veth-sim-host` / `veth-sim-ns` may linger.
Tear them down by hand:

```bash
sudo ip netns delete nl6sim
sudo ip link delete veth-sim-host
# nl6's own FORWARD rule, every copy
while sudo iptables -D FORWARD -i veth-sim-host -m comment --comment nl6 -j ACCEPT 2>/dev/null; do :; done
```

Older releases inserted the rule without the comment and could leave several copies.
A crash on a host without the comment match leaves one untagged copy too (see [Network namespace](network-namespace.md#iptables-forward-rule)).
Remove them with a second loop.
It also removes an identical rule you added yourself.

```bash
while sudo iptables -D FORWARD -i veth-sim-host -j ACCEPT 2>/dev/null; do :; done
```

See [Network namespace](network-namespace.md) for the full bridge anatomy.
