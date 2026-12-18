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
