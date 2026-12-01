---
sidebar_label: "Network namespace"
description: "Learn what the nl6sim namespace contains, how to inspect it, when to run without it, and which rp_filter and FORWARD settings to tune."
---

# Manage the network namespace

By default, nl6 runs every simulated device inside a dedicated Linux network namespace named `nl6sim`.
This page covers what that namespace contains, why the simulator prefers it over the root namespace, and the `rp_filter` / `FORWARD` knobs you may need to tune.

**The namespace name.** The namespace was historically `opensim` (inherited from the `l8opensim` fork origin) and is now `nl6sim`, to match the project.
The simulator only creates and cleans up its own `nl6sim` namespace.
After upgrading a deployment that previously ran under `opensim`, remove the orphaned namespace once with `sudo ip netns delete opensim` (and `sudo ip link delete veth-sim-host` if it lingers).
Update any operator scripts or rescue tooling that grep `ip netns list` for `opensim`.

## Why the namespace?

Running TUN interfaces directly in the host namespace leaks every simulated device into `systemd-networkd`, `NetworkManager`, and any firewalld / UFW / nftables policy that's installed.
At 30k interfaces the overhead is not subtle.
The `nl6sim` namespace gives the simulator a clean room with a single controlled bridge back to the host.

## Anatomy

- **Namespace:** `nl6sim` (created and torn down by the simulator).
- **Bridge:** a veth pair, `veth-sim-host` in the host namespace, `veth-sim-ns` inside `nl6sim`.
- **Host end:** `veth-sim-host` carries `10.254.0.1/30`.
- **Namespace end:** `veth-sim-ns` carries `10.254.0.2/30` and the namespace's default route points at `10.254.0.1`.
- **Per-device TUNs:** each simulated device gets a TUN interface inside the namespace with its configured IP address.

## iptables FORWARD rule

At startup the simulator removes every tagged copy of its rule that an earlier exit left behind, then runs:

```bash
iptables -I FORWARD 1 -i veth-sim-host -m comment --comment nl6 -j ACCEPT
```

…and removes it on clean shutdown.
The comment marks the rule as nl6's own.
nl6 deletes only rules that carry it, so an identical rule you added yourself stays.
Untagged copies that older releases left behind stay too.
[Troubleshooting](troubleshooting.md) shows how to remove them.

Some hosts cannot load the iptables comment match, for example legacy iptables in a rootless container.
There the tagged insert fails and nl6 falls back to `iptables -I FORWARD 1 -i veth-sim-host -j ACCEPT`.
It inserts that rule only when `iptables -C` reports no match, so the chain never holds more than one untagged copy.
On clean shutdown nl6 removes it only if this run inserted it.
After an unclean exit the untagged copy stays, and no later run deletes it, because nl6 cannot tell it from a rule you added.
If the host later gains the comment match, the chain holds that untagged copy and one tagged copy.
When the xtables lock stays busy for 5 seconds on the insert, nl6 logs a warning and inserts no rule, tagged or untagged.
When the lock is busy only while nl6 removes leftover copies, it warns and still inserts, so the chain holds two tagged copies until the next stop removes both.
Only the legacy backend takes the xtables lock. `iptables-nft` does not wait on it.
The rule exists because hosts with Docker installed default the `FORWARD` chain to `DROP`, which silently blocks per-device flow-export UDP from reaching the collector.
Without the rule the simulator logs a warning and flows disappear on such hosts.
A rule that cannot be installed does not stop startup, because many hosts do not need it.

**iptables is required on the host.** The container image ships `iptables` for this reason.
Bare-metal hosts need `iptables` (or `iptables-nft`) available and on the simulator's `PATH`.

See [Flow export how-to](flow-export.md#prerequisites-for-per-device-source-ip) for the full context.
Per-device source IPs route out of the namespace via this FORWARD rule.

## Run in Docker: AppArmor

Docker's default AppArmor profile denies the `mount --make-shared /var/run/netns` that `ip netns add` runs.
On a host with AppArmor enabled, such as Ubuntu, the simulator then cannot create `nl6sim`.
It exits at startup with a log line like this:

```text
create network namespace "nl6sim": failed to create namespace: exit status 1, output: mount --make-shared /var/run/netns failed: Permission denied
```

The simulator also exits when the namespace exists but the veth pair or the default route inside the namespace cannot be built.
It exits as well when a leftover `nl6sim` namespace from an earlier run cannot be removed.
The log line then contains `remove leftover namespace`.
Without the namespace or a complete veth pair, `10.254.0.1` would not be reachable from the devices, and every export addressed to it would be lost while counting as sent.
Without the default route, exports to `10.254.0.1` would still arrive, but exports to an off-host collector would be lost.

Run the container without the AppArmor profile.
In Compose:

```yaml
services:
  simulator:
    security_opt:
      - apparmor=unconfined
```

With `docker run`, pass `--security-opt apparmor=unconfined`.
The option has no effect on hosts without AppArmor.

## Run without the namespace: `-no-namespace`

Pass [`-no-namespace`](../reference/cli-flags.md#core-flags) to run everything in the root namespace.
This flag is the only way the simulator runs in the root namespace.
When the namespace cannot be created, the simulator exits instead of falling back.
Useful for one-off debugging.
Don't use this at scale.
`systemd-networkd` interference will destroy throughput.

## Inspect the namespace

```bash
# List namespaces
ip netns list

# Interface inventory inside the namespace
sudo ip netns exec nl6sim ip addr

# Routing table inside the namespace
sudo ip netns exec nl6sim ip route

# Verify reachability to a collector from inside the namespace
sudo ip netns exec nl6sim ip route get 192.168.1.10

# ICMP reachability (useful while debugging flow export)
sudo ip netns exec nl6sim ping -c 1 192.168.1.10
```

## `rp_filter`

Reverse-path filtering in the kernel can silently drop packets whose source IP isn't reachable back through the receiving interface.
Two sides are relevant:

- **Simulator side.** At namespace setup the simulator sets, on the **host**, `net.ipv4.ip_forward=1`, `rp_filter=0` on `all` and on `veth-sim-host`, and `forwarding=1` on `veth-sim-host`. Nothing is set inside `nl6sim`. No user action needed.
- **Collector side.** The collector host may need `rp_filter` relaxed, because packets carry simulated device source IPs it has no route back to. See [Flow export → Prerequisites](flow-export.md#prerequisites-for-per-device-source-ip).

## When bring-up fails

See [Troubleshooting](troubleshooting.md) for common failures: TUN module not loaded, namespace already present from a previous run, and veth-pair cleanup edge cases.
A missing `iptables` binary is covered under [iptables FORWARD rule](#iptables-forward-rule) above.
