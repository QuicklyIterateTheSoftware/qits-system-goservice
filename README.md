# This repository

> Replace this file with a description of what this component is and does.

This is a **component repository** of a qits project. It was created blank and attached to its
project's wrapper repository as a submodule, at `components/<component>/<repository>` — the
directory says which component it belongs to, and its name tells a reader the role it plays
(`-service`, `-daemon`, `-frontend`, `-app`, `-cli`, `-oci`, `-javalib`/`-jslib`). The name decides
nothing: what kind of component it is is stated in `.config/qits/repository.yml`
(`repository: { archetype: DAEMON }`) or when it is created.

The wrapper is the project: a repository that is not one of its `.gitmodules` entries is not part of
the project, and reconciling the wrapper is what puts a stray one back.

## Files

- `.config/qits/repository.yml` — this repository's qits configuration: its actions and bootstrap
  chain. It is read in-container per workspace from your branch's checkout, so editing it is an
  ordinary commit.
- `.gitignore` — build output and local state, per language. Add yours as the component grows.

## Lease requirements on target capabilities (qits-4171)

A lease may name `requires` (today only `kvm`): the capabilities its target's runner must report
true in its hello. It is stored in the lease's spec as `spec.requires`, which the runner reads.
An unknown or repeated value answers 400 `UNKNOWN_CAPABILITY`; a pin (`pinTargetId`) to a target
that reported the capability as not true answers 409 `CAPABILITY_UNSUPPORTED`. Placement asks only
capable targets: while no connected target is, the lease stays `QUEUED` with the detail
`waits for a target with kvm (connected: workstation=no, ws-proof=no)`, and it is placed once one
connects. A release work volume held with `?requires=kvm` goes only to a capable target. A
target's view shows what its runner reported under `capabilities`.

## Host cleanup and its scope (qits-4262)

Each target's host cleanup runs on its runner, relayed over the control socket like the other
`/system/api/targets/{id}/docker/*` doors (`{id}` is the target's id or name):

- `POST /system/api/targets/{id}/docker/gc/images` — `{dryRun, minAge, keep[], keepPrefixes[]}`,
  the body qits-containers-service's `gc/images` took
- `POST /system/api/targets/{id}/docker/gc/volumes` — `{dryRun, minAge}`
- `POST /system/api/targets/{id}/docker/gc/build-cache` — `{dryRun, keepStorageBytes, builderKeepStorageBytes}`

An absent or null `dryRun` is a dry run: nothing is removed unless the caller says so. `minAge` is
an ISO-8601 duration as `java.time.Duration.parse` reads it (`PT2H`, `P1D`); anything else, or a
negative keep-storage, answers 400 and the runner is not asked. The request goes to the runner as
the docker frame's `gc` (the op `GC_IMAGES`, `GC_VOLUMES` or `GC_BUILD_CACHE`), and the answer is
the runner's report verbatim — qits-containers-service's response shapes plus the `scope` it
applied and the `targetId`. 404 no such target; 409 `TARGET_OFFLINE` when its runner is not
connected, `RUNNER_TOO_OLD` ("the runner on <target> is too old for host cleanup") when the runner
refuses the op; 502 `DOCKER_FAILED` when it answers FAILED (its detail is the message); 504 after
615 s without an answer (the runner prunes for up to 600 s). Every run, dry or not, is a row in the
target's docker audit trail (`DOCKER_GC_*`, the request as its args). Roles: the docker write
doors' (`qits:admin`, `qits:admin-agent`, `qits:desk-admin`) plus `qits:system`, which is what
qits-orchestrator's peer calls carry.

What a runner may remove is its target's `hostCleanup`, never the request: shown on the Target
resource, set with `PATCH /system/api/targets/{id}` `{"hostCleanup": "NODE"}` (OWN or NODE, any
case; absent or null leaves it) and sent in every Estate frame as `hostCleanup` — a change sends
the estate to a connected runner at once. The runner applies the latest to the on-demand doors and
to its scheduled housekeeping pass.

- `OWN` (the default, `host_cleanup` defaults to it): only dangling images and build cache go;
  every other image and every volume is kept `OUT_OF_SCOPE`.
- `NODE`: also unused, unpinned tagged images and anonymous unused volumes — for a node the
  platform has to itself, such as `localhost`. People's own machines (`qits-laptop`,
  `workstation`) stay `OWN`.

`DISK_USAGE` and `VOLUME_SIZES` (`docker/disk-usage`, `docker/volume-sizes`) are waited for 135 s,
as the runner walks every volume for them; `disk-usage` answers docker's four stores (Images,
Containers, Local Volumes, Build Cache), each with `TotalCount`, `Active`, `Size` and `Reclaimable`.
