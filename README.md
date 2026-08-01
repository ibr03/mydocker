# mydocker

A minimal container runtime written from scratch in Go, built as a learning project to understand the Linux primitives that make containers work: namespaces, chroot, and cgroups. No third-party container libraries are used — everything goes through the `syscall` package directly.

This is **not** production software. It's a hand-written learning tool, tested on WSL2 (Ubuntu) with a real Linux kernel. It should only be run inside a Linux environment (WSL2, a VM, or bare metal) with root access.

## What it does

- Spawns a process into new **UTS**, **PID**, **mount**, **user**, and **cgroup** namespaces
- Uses a rootless-container trick: the process appears as `root` *inside* the container while mapping to your normal unprivileged user on the host
- `chroot`s into a real root filesystem (Alpine Linux) and mounts a fresh `/proc`, so tools like `ps` only see the container's own processes
- Enforces CPU and memory limits via **cgroups v2**
- Provides a small CLI: `run` (start a container) and `ps` (list running containers)

## What it does NOT do

- **No networking** — the container shares the host's network namespace
- **No image pulling** — no Docker Registry API support; you provide a root filesystem yourself (see setup below)
- **No overlayfs / copy-on-write layers** — the rootfs is chrooted directly, so container writes persist into the same directory on disk across runs
- **No daemon or persistent container state** — `ps` works by reading cgroup directories that exist while a container is running; there's no tracking of stopped/exited containers

## Requirements

- A Linux environment with a real kernel (WSL2 is fine) — **not** a container itself, since it needs to create namespaces and mount things
- **cgroups v2** (the unified hierarchy) mounted at `/sys/fs/cgroup`. Check with:
  ```bash
  mount | grep cgroup
  ```
  You should see a single `cgroup2` mount, not the older v1-style split hierarchy.
- Root access (via `sudo`)
- Go 1.24 or later
- `curl` or `wget`, to download a root filesystem

## Setup

### 1. Clone and build

```bash
git clone https://github.com/ibr03/mydocker.git mydocker
cd mydocker
go build -o mydocker .
```

Build as your normal user (**not** with `sudo`) — this matters. The compiled binary needs to be owned by your regular user, because the container process re-execs this same binary *after* dropping from root down to your mapped unprivileged UID inside the new user namespace. If the binary is root-owned, that re-exec fails with a permission error.

### 2. Get a root filesystem

This project doesn't pull images — you need to supply a root filesystem directory yourself. Alpine Linux's minimal rootfs is a good lightweight choice:

```bash
mkdir -p alpine-rootfs
cd alpine-rootfs
curl -O https://dl-cdn.alpinelinux.org/alpine/v3.20/releases/x86_64/alpine-minirootfs-3.20.3-x86_64.tar.gz
sudo tar -xzf alpine-minirootfs-3.20.3-x86_64.tar.gz
rm alpine-minirootfs-3.20.3-x86_64.tar.gz
cd ..
```

Then hand ownership of the whole tree to your normal user:

```bash
sudo chown -R $(id -u):$(id -g) alpine-rootfs
```

This is required: the container process, despite appearing as `root` inside its own user namespace, is really just your unprivileged host UID underneath. If the rootfs is still root-owned (from `sudo tar`), the container can't create new files or directories inside it (e.g. mounting `/proc` or `/sys/fs/cgroup` requires creating those directories first).

The `alpine-rootfs/` directory is expected to sit alongside the binary, in the same working directory you run `mydocker` from.

## Usage

Run a command in a new container:

```bash
sudo ./mydocker run /bin/sh
```

With resource limits:

```bash
sudo ./mydocker run --cpu 20 --mem 128M /bin/sh
```

- `--cpu` — percent of one CPU core the container may use (default: `50`)
- `--mem` — memory limit, e.g. `256M`, `1G` (default: `256M`)

List running containers:

```bash
sudo ./mydocker ps
```

`sudo` is required for `run` because creating cgroup directories and writing to cgroup control files needs real root privilege, even though the container's own process ends up unprivileged.

## How it works

**Two-phase re-exec.** The binary re-executes itself with a marker environment variable to distinguish "I'm the setup process" from "I'm the process that should become the container's init." The setup process configures namespaces and cgroups, then spawns a child into them; the child (detecting the marker) does the actual `chroot` + mount work and finally `exec`s into the user's requested command, replacing itself entirely.

**Namespaces** (`CLONE_NEWUTS | CLONE_NEWPID | CLONE_NEWNS | CLONE_NEWUSER | CLONE_NEWCGROUP`), all created together via `SysProcAttr.Cloneflags` on the spawned child:
- `NEWUSER` — remaps container UID 0 to your real host UID via `UidMappings`/`GidMappings`, so the container looks like it's running as root without holding real root privilege on the host
- `NEWUTS` — isolated hostname
- `NEWPID` — isolated process IDs; the container's command becomes PID 1 in its own namespace
- `NEWNS` — isolated mount table, so mounts made inside the container (a fresh `/proc`, `cgroup2`) don't leak onto the host
- `NEWCGROUP` — isolated view of the cgroup hierarchy, so the container only sees its own cgroup

**Filesystem isolation.** Before chrooting, the mount namespace is marked private (`MS_PRIVATE | MS_REC`) — this has to happen *before* `chroot`, since remounting propagation requires the target to be an actual mount root, and after chrooting `/` no longer refers to one. Then `chroot` into `alpine-rootfs`, followed by mounting a fresh `procfs` at `/proc` so `ps` reflects only the container's own PID namespace.

**Resource limits.** A dedicated cgroup v2 directory is created per container run (`/sys/fs/cgroup/mydocker/container-<pid>`), with `cpu.max` and `memory.max` written before the container process starts. The new process is placed into this cgroup at `clone()` time via the modern `CgroupFD`/`UseCgroupFD` mechanism, avoiding the older race-prone approach of writing a PID into `cgroup.procs` after the fact. The cgroup directory is removed once the container exits.

## Verifying it works

Check namespace isolation from inside a running container:

```bash
sudo ./mydocker run /bin/sh
# inside:
whoami      # root
hostname    # mydocker-container
ps aux      # only the container's own processes
```

Check that the host sees the container process as your unprivileged user, from a separate terminal:

```bash
ps aux | grep /bin/sh
```

Check cgroup limits landed:

```bash
# inside the container:
cat /sys/fs/cgroup/cpu.max
cat /sys/fs/cgroup/memory.max
```

Stress-test the CPU limit — inside the container:

```bash
sh -c 'while true; do :; done' &
```

then from the host, `top` should show that process capped around your configured `--cpu` percentage rather than 100%.

## Project structure

```
.
├── main.go           # everything: CLI, namespace setup, chroot, cgroups
├── alpine-rootfs/    # root filesystem for containers (user has to curl and unzip)
├── go.mod
└── README.md
```

## References

- [Primer on Linux container filesystems](https://michalpitr.substack.com/p/primer-on-linux-container-filesystems)
- [Linux container from scratch](https://michalpitr.substack.com/p/linux-container-from-scratch)
- [Linux namespaces man page](https://man7.org/linux/man-pages/man7/namespaces.7.html)
- [cgroups v2 documentation](https://www.kernel.org/doc/Documentation/cgroup-v2.txt)

## License

Created for educational purposes. No license applied.