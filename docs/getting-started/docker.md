---
sidebar_label: "Docker"
description: "Pull and run the nl6 container image from GHCR with the privileges it needs, build the image locally, or run the stack with Compose."
---

# Install with Docker

The simulator is published as a single container image at `ghcr.io/labmonkeys-space/nl6`, built from the root `Dockerfile` and pushed to the GitHub Container Registry.
A release tag pushes `:<version>` and moves `:latest`; every push to `main` refreshes the floating `:rc` tag.

## Pull and run the simulator

```bash
docker pull ghcr.io/labmonkeys-space/nl6:latest

# The simulator needs TUN + netns privileges: NET_ADMIN to create interfaces
# and SYS_ADMIN to enter the namespace (setns). --network=host isn't strictly
# required but makes the HTTP control plane reachable on :8080 directly.
# apparmor=unconfined lets the simulator create the nl6sim namespace under
# Docker's default AppArmor profile; without it the simulator exits.
docker run --rm -it \
  --cap-add=NET_ADMIN \
  --cap-add=SYS_ADMIN \
  --security-opt apparmor=unconfined \
  --device=/dev/net/tun \
  --network=host \
  ghcr.io/labmonkeys-space/nl6:latest \
  -auto-start-ip 192.168.100.1 -auto-count 10
```

**Host FORWARD policy.** On hosts with Docker installed, the default `FORWARD` chain in iptables is `DROP`.
The simulator inserts a `FORWARD -i veth-sim-host -m comment --comment nl6 -j ACCEPT` rule at startup so per-device flow exporters can reach external collectors.
On clean shutdown the rule is removed.
See [Flow export → Prerequisites](../ops/flow-export.md#prerequisites-for-per-device-source-ip).

## Build the image locally

```bash
# Host platform
make docker-build

# Multi-platform, pushed to the registry
make docker-push
```

The `docker-push` target pushes `linux/amd64` + `linux/arm64`.
Override the tag list with `DOCKER_TAGS="..."`.

## Run the stack with Compose

```bash
make docker-up     # docker compose up --build
make docker-down   # docker compose down
```

`compose.yml` runs two services:

- **`simulator`**: the image above with `NET_ADMIN`, `SYS_ADMIN`, `/dev/net/tun` and `security_opt: [apparmor=unconfined]`, publishing `8080` (control plane) and `161/udp`. Flags go in as CMD overrides: `docker compose run simulator -auto-start-ip 192.168.100.1 -auto-count 5`.
- **`bootstrapper`**: waits for the simulator's healthcheck, replays `inventory/devices.json` through the REST API with `scripts/fleet.sh`, then exits. No manifest is a clean no-op; copy `inventory/devices.example.json` to `inventory/devices.json` to opt in. The simulator has no on-disk persistence, so the manifest is what survives `compose down && compose up`.
