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

## Installing a target (qits-5481)

Declare a target (`POST /system/api/targets`, `qits targets create`, or System → Targets) and paste
the one line it answers on the machine, as a user who may use `sudo`:

    curl -fsSL --connect-timeout 15 --speed-limit 1 --speed-time 30 -H 'Authorization: Bearer <registration token>' https://system.qits.<domain>/system/api/targets/install.sh | sudo env \
      QITS_SYSTEM_RUNNER_URL='…' QITS_SYSTEM_RUNNER_ID='…' QITS_SYSTEM_RUNNER_REGISTRATION_TOKEN='…' QITS_SYSTEM_RUNNER_SLOTS='…' sh

- **The machine has to reach the private network first**, as this service is private. One outside
  needs two things: it joins as a node (`qits nodes invite --node <name> --outside`), and its use of the
  shared network of the services is on (nodes-15). `qits nodes shares use` switches it, first with
  `--state trial`, then `--state on`; joining alone gives no way to this service while it is off. Without
  a way the curl ends after 15 seconds with `Failed to connect` or a timeout, and nothing is installed.
- **Each load has a limit**: 15 seconds to connect, and 30 seconds in which nothing arrives. There is no
  total one, so a slow link still finishes.
- **The token in the line is visible on the machine** (`ps` while it runs, the shell's history after). The
  script itself hands it on by stdin or environment only.
- **`install.sh` joins the old VPN** (`qits-node-tunnel join` at qits-network-access) with the registration
  token, as the runner and its leases use that VPN's DNS still. It does so on every run: a tunnel that is
  up may belong to a deleted target, whose peer is gone. For the same target and key the answer is the peer
  it has. The join restarts the tunnel, so the script waits up to 60 seconds until this service answers.
  A machine that cannot join gets its runner all the same, with a warning.
- **Rotate for a fresh line** (`POST /system/api/targets/{id}/registration-token`). The previous token ends.
  An unused one ends after 24 hours: the line then gets a 401, and a runner that was started with it but
  never registered is refused. A runner that registered has a client of its own and needs the token no more.
  To install a machine again, rotate; deleting its target revokes its peer in the old VPN, and with it
  perhaps its only way to this service.
- `target.onboarding_token_id` is of the time when the line went through qits-onboarding (qits-4232).
  Nothing reads or writes it; it stays so that the version before can still start.

## How long the events are kept (qits-5391)

Each event declares it (`internal/targets/events.go`): `TargetDeleted` for good;
`TargetLeaseChanged` 10 days; `TargetLoginChanged`,
`TargetConnectionChanged`, `TargetRenamed`, `TargetOomKilled`, `TargetMaintenanceStarted` and
`TargetMaintenanceEnded` 30 days.

## What is an event (qits-5566)

An event on qits-events says how something came out, and another service or a person acts on it. Progress,
measurements and settings are none. `allowedEvents` (`internal/targets/allowedevents_test.go`) names each
event of this service with its reason, and a test fails on one that is not there. Each is sent on a change
only: a connection state, a sign-in or a lease state reported again sends nothing.

A `TargetLeaseChanged` is sent for the outcome of a lease alone: `EXITED` and `FAILED` (what ran on it is
over), then `ENDED` (it is given back). `QUEUED`, `GRANTED`, `RUNNING`, `ENDING`, an OOM kill in a lease that
runs on, and an applied memory limit are on the live stream alone. An owner that starts a workspace on
`GRANTED` and `RUNNING`, or a command once its limit is applied, has to follow that stream.

## The live stream of the leases (qits-5566)

`GET /system/api/live` sends every change of a lease after its commit, as server-sent events (package
`live` of qits-integrations-golib): first the leases that `listLeases` answers for the caller, then
`ready`, then the changes. Roles, scope and the filters `slotType`, `targetId` and `ownerApp` are those of
`listLeases` (`leaseScope`). qits-system-golib has the client (`leases.Client.FollowLeases`).

`internal/targets/live.go`: a commit only wakes one reader, which reads the leases by index and
publishes them; the hub sends each connection what is new to it. So a write of a lease cannot be
forgotten as long as it goes through `withTx`, and the allocation pass waits for nothing. Every 5 s a
second read finds what another instance changed. Nobody connected: nothing is read.

An ended lease sends `ENDED` with its exit code, and never `gone` behind it. One that ended while a
reader was away is not in the state it gets, and it reads that lease by its id.

## A target is named by its name (qits-4393)

Every `{id}` of `/system/api/targets/{id}...`, the `targetId` query of the leases and the work
volumes, `targetId` of a held work volume, and `pinTargetId` and `avoidTargetId` of a new lease take
the target's name or its id. `internal/server/resolve.go` is the one place that resolves it, after
the role check. An unknown name is 404 "No target x". Names are unique, and
text in the form of an id (8-4-4-4-12) is only ever an id: a new target cannot have such a name. Text
that is neither a name nor an id is 404 without a query. A node is named by its hostname, its id, or `local`.

Answers name a target and a project once (qits-4943): `targetName`, `pinTargetName`, `avoidTargetName`
and `projectSlug`, and `name` in the capacity and the usage. Two ids stand beside a name still: a
lease's `targetId`, and the registration check's, which qits-network-access compares. A name is null
also when the target is gone or the names cannot be read, and `projectSlug` while qits-projects does
not say it, so null never proves that there is no target, pin or project. Requests, events and
the runner's frames carry the ids as before.

**A target can be renamed** (qits-4999): `PATCH /system/api/targets/{id}` `{"name": "<new name>"}`,
under the rules of the create (400 for a malformed or reserved name, 409 `TARGET_NAME_TAKEN`); absent
or null leaves it. The id stays, and runner, leases, sign-ins and settings hang on the id, so nothing
moves on the node. From then on the old name is an unknown name, so a script that uses it answers 404.
Events and metrics carry the new name. A `TargetRenamed` event (`targetId`, `targetName`,
`previousName`) says so to other services, and a `TargetLoginChanged` with the login as it was follows
for the consumers that keep the name from that one. What was written before keeps the old name: past events, ended leases' details and the
title and text of an open sign-in issue, which is still resolved, because it is found by the id.

**A new name is a DNS label**, on create and on rename: a lower-case letter, then lower-case letters,
digits and hyphens, at most 63 characters, no hyphen at the end. Until qits-4999 a name could have 64
characters and end with a hyphen: a target named so keeps working and is found by that name.

`QITS_GOLDEN_UPDATE=true go test -run TestGoldenMasters ./internal/contracts` writes the answers in
`golden-masters/`. A new state or operation goes into `index.json` by hand first.
`TestGoldenEvents` holds the events (qits-5244), and writes them under the same variable: the payloads
each recorded request publishes, and those of the scenarios in `golden_events_test.go`, under
`golden-masters/events/`, for what no request publishes. The consumers' message pacts are built from them.

## The generated API (qits-4859)

`openapigen` makes `internal/apigen`, the types and the routes, from `docs/openapi.yml`. Run it after a
change there and commit what it writes: `go run qits.wohlben.eu/qits-integrations-golib/openapigen generate`.
The release's gate runs its `check`. A status, a field or an enum value the document lacks does not
compile. A refusal (`syserr`) of a status the operation does not name there is a 500, so a new one goes
into the document first. The routes that are no operation stand in `openapigen.yaml`.

## Lease requirements on target capabilities (qits-4171)

A lease may name `requires` (today only `kvm`): the capabilities its target's runner must report
true in its hello. It is stored in the lease's spec as `spec.requires`, which the runner reads.
An unknown or repeated value answers 400 `UNKNOWN_CAPABILITY`; a pin (`pinTargetId`) to a target
that reported the capability as not true answers 409 `CAPABILITY_UNSUPPORTED`. Placement asks only
capable targets: while no connected target is, the lease stays `QUEUED` with the detail
`waits for a target with kvm (connected: workstation=no, ws-proof=no)`, and it is placed once one
connects. A release work volume held with `?requires=kvm` goes only to a capable target. A
target's view shows what its runner reported under `capabilities`.

## An image build on the node's shared builder (qits-5338)

A step that builds an image inside a RELEASE lease asks for the node's shared BuildKit first. The runner
keeps the builds; nothing is stored here. A service builds only in its own leases, an operator in any.

- **Begin**: `PUT /system/api/leases/{id}/image-builds/{buildId}` `{"image": "<name>"}` answers
  `{"address": "tcp://…", "detail": null}`. A null `address` says the shared builder cannot be had, and
  `detail` why: build with the request's own builder. `buildId` is the caller's, 1 to 128 of
  `[A-Za-z0-9._-]`. A repeat before the end answers the same, so ask again after a 504.
- **End**: `DELETE` on the same path answers 204, also for a build nobody began and a lease that ENDED.
  Repeat it until it answers 204.
- **Refusals**, all 409: `NOT_A_RELEASE_LEASE`; `LEASE_NOT_RUNNING` (begin only);
  `IMAGE_BUILD_REFUSED` (begin only: the runner cannot take the build now, wait and ask again);
  `SHARED_BUILDER_UNSUPPORTED` (the target's runner did not report the capability `sharedBuilder`, so it
  is not asked); `TARGET_UNAVAILABLE` (its runner is not connected). 502 `DOCKER_FAILED`: the runner failed.
- **504 `RUNNER_TIMEOUT`** after `QITS_SYSTEM_TARGETS_IMAGE_BUILD_TIMEOUT` (default `15s`): a begin may
  have to start the builder.

## A project's own session files (qits-4739)

A `WORKSPACE` lease names its project's id in `spec.project`. The runner gives the
container a session volume of that project, so it does not see other projects' session files. A runner
that cannot do this ignores the field and shows the shared files, so it is never given such a lease:

- **A new spec must name it.** A create or a new spec of a `WORKSPACE` lease without
  `spec.project`, or with null, answers 400 `PROJECT_REQUIRED`: its container would see every
  project's session files. The other lease types are not asked for one.
- **Placement** asks only targets whose runner's hello reports `projectSessions` true. While no
  connected one does, the lease stays `QUEUED` with the detail
  `waits for a target with projectSessions (connected: lab=no)`; a pin or a work volume on a target
  without it says `(pinned to: lab=no)`. Another target without it does not hold the lease up.
- **A door that knows the target** (its place, its work volume or its pin) answers 409
  `PROJECT_SESSIONS_UNSUPPORTED`: a create, a new spec, and a refresh, which makes the container again.
- `spec.project` is a letter or digit, then up to 63 letters, digits, `_` or `-`, because it becomes
  part of a docker volume's name. Anything else is 400, and so is `spec.project` on a `RELEASE` or
  `IMAGE_BUILD` lease.
- **A lease from before that rule** may have no project. It is placed, listed, refreshed and ended as
  before. A refresh makes its container again with the shared files it saw already. It gets a project
  when its owner sends a new spec, or ends it and creates another.
- **When a target's runner is put back to one without `projectSessions`**, a lease it has not started
  yet is left out of its estate. One that ran already stays in, because the runner would remove its
  container otherwise. End such leases before you put a runner back.

## Sign-ins and login issues (qits-4997)

`POST /system/api/targets/{id}/sign-ins` `{"harness": "claude"}` runs the harness's login on the
target's runner. A login that is present settles it at once, and nothing is renewed.

- **`"renew": true` signs in although the login is present.** It goes on the `signIn` frame only when
  true, and only to a runner whose Hello has the capability `renewsSignIn`. For any other runner the
  door answers 409 `RUNNER_CANNOT_RENEW` and starts nothing: that runner would ignore `renew` and
  report success. Upgrade the target's runner first.
- **Login issues.** A sweep files one ISSUE at qits-projects per login that is absent, and one for the
  shared claude login in qits-egress, when that is missing, unusable, fails to refresh, or expires
  soon (its `refreshExpiresAt`). The issue resolves by itself once the login is healthy and its expiry
  is outside the warning time.
- **The shared login's issue names the command**, `qits targets sign-in --target <name> --harness claude
  --renew`: on a registered, connected target that runs agents, one whose runner can renew first, then
  the first by name. A long refresh error is cut, because qits-projects refuses an issue description
  above 280 characters.
- **Configuration**, all under `QITS_SYSTEM_TARGETS_LOGIN_ISSUES_`: `ENABLED` (default `true`),
  `PROJECT` (`qits`), `INTERVAL` (`60s`, between sweeps), `CONFIRM` (`5m`, how long a login must need a
  sign-in before the issue is filed) and `EXPIRY_WARNING` (`72h`, how long before the expiry the shared
  login's issue is due; `0` turns the early warning off, and no date means no warning).

## Host cleanup and its scope (qits-4262)

**The agent of a node cleans it up by itself** (nodes-16, `qits nodes cleanups list`), and it has no
way to be asked for a run. So `gc/images` stays for a person whose disk fills up, until nodes-control
has one (nodes-109). `gc/build-cache` brings the pins to the runner's own builder (qits-5447). Nothing here
removes volumes any more (qits-5496).

Each target's host cleanup runs on its runner, relayed over the control socket like the other
`/system/api/targets/{id}/docker/*` doors (`{id}` is the target's id or name):

- `POST /system/api/targets/{id}/docker/gc/images` — `{dryRun, minAge, keep[], keepPrefixes[]}`,
  the body qits-containers-service's `gc/images` took
- `POST /system/api/targets/{id}/docker/gc/build-cache` — `{dryRun, keepStorageBytes, builderKeepStorageBytes, keepImages[]}`;
  the runner's own builder is cleaned by `keepImages`, the images in use, never by size (qits-5447).
  The two sizes count only for a runner from before qits-5496

An absent or null `dryRun` is a dry run: nothing is removed unless the caller says so. `minAge` is
an ISO-8601 duration as `java.time.Duration.parse` reads it (`PT2H`, `P1D`); anything else, or a
negative keep-storage, answers 400 and the runner is not asked. The request goes to the runner as
the docker frame's `gc` (the op `GC_IMAGES` or `GC_BUILD_CACHE`), and the answer is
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
the estate to a connected runner at once. The runner applies the latest to `gc/images`, and to its scheduled housekeeping
pass as long as it has one (it ends with qits-5496).

- `OWN` (the default, `host_cleanup` defaults to it): only dangling images go; every other image
  is kept `OUT_OF_SCOPE`.
- `NODE`: also unused, unpinned tagged images — for a node the
  platform has to itself, such as `localhost`. People's own machines (`qits-laptop`,
  `workstation`) stay `OWN`.

`DISK_USAGE` and `VOLUME_SIZES` (`docker/disk-usage`, `docker/volume-sizes`) are waited for 135 s,
as the runner walks every volume for them; `disk-usage` answers docker's four stores (Images,
Containers, Local Volumes, Build Cache), each with `TotalCount`, `Active`, `Size` and `Reclaimable`.
After a `docker system df` that timed out, the runner answers `DISK_USAGE` `FAILED` at once for its
backoff window (1 h by default, "backing off since <time>", qits-4367): 502 `DOCKER_FAILED` here.

The image report's kept reasons also include `BUSY` (a large image the runner held back while an
image build ran on the node; the next run takes it) and `NOT_ATTEMPTED` (docker stopped answering
the runner's liveness probe between two removals), and its `stopped` says why a run stopped early
(qits-4367). The door relays them verbatim and decodes none of them.

## Two things an admin may ask of a machine (nodes-15)

For the trials of the nodes' shared networks. Both are fixed modes of the runner's helper on the machine, and take no command:

- `POST /system/api/targets/{id}/tunnel-pause` `{"minutes": 15, "reason": "…"}` takes qits-node-tunnel away for 1 to 15 minutes. The machine has its
  own timer to bring it back before it goes. The answer has `backAt`, and in `cutOff` who loses the tunnel meanwhile, such as workspaces.
  The target is offline in a pause, and one that is offline for 5 minutes loses its releases (`OFFLINE_GRACE`, `ABSENT_DEADLINE`). So this service allows it only for a
  target that is in maintenance until 5 minutes after the pause, 409 `NOT_IN_MAINTENANCE`, and that holds no work of a release and no lease that starts or ends, 409 `TARGET_BUSY` with
  their names.
- `POST /system/api/targets/{id}/use-off` `{"reason": "…"}` runs `nodes-agent use off`: the machine uses no shared network any more.

Roles: `qits:admin`, `qits:admin-agent` and `qits:desk-admin`. Only a runner whose Hello says `nodeModes` is asked, any other is a 409 `RUNNER_TOO_OLD`. What the
machine refuses is a 409 `NODE_REFUSED`, for example a second pause while one runs, a pause while the runner updates the tunnel or nodes-agent, or a use-off in the seconds in which nodes-agent is being replaced; 504 after 135 s without
an answer, when it may have done it all the same. No pause begins later than a minute after the runner was asked. The docker audit has two rows, `DOCKER_TUNNEL_PAUSE` or
`DOCKER_USE_OFF`: `ASKED` with the caller and the reason before the machine is asked, without which it is not asked, and the outcome. After a 504 a third one has the late answer, if one comes
within 10 minutes and this service was not restarted.

## Target disk: gauges, history and the alert (qits-4266)

Every runner reports the disk docker keeps its data on in its usage frame every 5 seconds (used and
total bytes). On 2026-12-20 the platform host's disk filled and every Postgres there refused writes,
with nothing to warn beforehand and no history to read afterwards. Now:

- **Gauges.** qits-system-go exports, through its own telemetry (every 60 s, source
  `_service/qits-system-go`), per target with `target.name` and `target.id`:
  `qits.target.storage.free`, `qits.target.storage.used`, `qits.target.storage.total` (bytes) and
  `qits.target.storage.free.ratio` (0..1); and, as one series each with no attribute, the target
  with the least room: `qits.targets.storage.free.min` and `qits.targets.storage.free.ratio.min`.
  Only a sample younger than a minute counts, so an offline target drops out instead of repeating
  its last figure (`internal/targets/storage_metrics.go`). Read them with
  `qits observe metrics --source _service/qits-system-go --name qits.target.storage.free`
  (`--history` for the points the buffer still holds).
- **The alert.** `.config/qits/observability.yml` declares two metric rules that qits-observability
  loads at each release: `target-disk-free-share` (WARN below 20 % free, CRIT below 10 %) and
  `target-disk-free-bytes` (WARN below 25 GiB, CRIT below 12 GiB), each on the lowest target's
  gauge, `max` over 2 minutes, so the value has to stay below for the whole window. A state change
  is a `RuleStateChanged` event; CRIT opens a work issue in the project, resolved when the rule
  leaves CRIT. `qits observe rules list` shows them. A rule pools every series of its metric, which
  is why it reads the lowest-target gauges rather than the per-target ones.
- **History.** qits-observability's telemetry buffer keeps about an hour of qits-system-go's
  metrics (a per-source byte quota and 120 points per series), so qits-system keeps the longer
  history itself (qits-5566, `internal/targets/disk_history.go`, table `target_disk_history`): per
  target and five minutes the lowest free bytes and the size of the disk, for 10 days.
  `GET /system/api/targets/{id}/disk-history?hours=24` answers it, oldest first; `{id}` is the
  target's name, `hours` is 1 to 240 (24 when absent), and every role that may read
  `targets/usage` may call it, `qits:agent` included:

      {"name": "ws-proof", "points": [
        {"at": "2026-12-27T14:00:00Z", "lowestFreeBytes": 492565823488, "totalBytes": 649296347136}]}

  Five minutes without a report have no point. A row is written with the first report of its five
  minutes, again when the free disk fell by 1 GiB more, and once more, exact, with the first report
  after them. While the database takes no writes, up to a day waits in memory. The rows older than 10
  days go with the hourly clean-up of the leases (`QITS_SYSTEM_LEASES_RETENTION_INTERVAL`).
  On the command line: `qits targets disk-history --target ws-proof --hours 24`.

## A runner image per target (qits-4294)

The runner image is pinned for the whole service by `SYSTEM_RUNNER` in `internal/config/Dockerfile.pins`
(which qits-maintenance bumps). That line decides the image and its version together (qits-4816):
`qits/qits-system-runner-go` is the Go runner, the only runner: since 2026-12-23 (qits-4818) the
line names it, so every target without its own image runs it. `qits/qits-system-runner` was the
Java runner, archived on 2026-12-23 (qits-4294); it gets no new tags and is no longer accepted
anywhere. Two variables override the line, each its own half: `QITS_SYSTEM_TARGETS_RUNNER_PIN` the
version, `QITS_SYSTEM_TARGETS_RUNNER_IMAGE` the name (without a registry host). The service refuses
to start with a name no runner is released under, the archived Java runner's included. A version
alone is taken for the image the line names and is not checked.

A target may carry its own runner image instead, so a runner build can be trialled on one target
while the others stay on the service pin:

- `PUT /system/api/targets/{id}/runner-image` `{"runnerImage": "registry.qits.<domain>/qits/qits-system-runner-go:<tag>"}`
  sets it; `DELETE` on the same path clears it, and the target follows the service pin again. Only
  a tag of the Go runner's repository (`qits/qits-system-runner-go`) on the service pin's registry
  is taken (no digest, other registry or repository, the archived Java runner's
  `qits/qits-system-runner` included): anything else answers 400. A target stored with a Java
  runner image before the archive follows the service pin. `install.sh` for such a target installs its full image. Roles: `qits:admin`, `qits:admin-agent`, `qits:desk-admin`. Each
  set and clear is a target audit row (`RUNNER_IMAGE_SET`, `RUNNER_IMAGE_CLEAR`) with who.
- The target's **effective pin** is its own image when set, else the service pin. It is what the
  runner's Hello is held to (a runner on another version is Acked with 0 slots, which drains it, and
  told to `Upgrade` to the pin's image), what `install.sh` installs when fetched with the target's
  pending registration token, and what the Target resource shows: `runnerImage` (null when none)
  and `runnerPin` `{version, image, source: TARGET|SERVICE}`.
- A change reaches a connected runner at once: one on another version is drained and told to
  upgrade; a draining runner whose pin moved back to the version it runs serves again. A target
  without a connected runner takes it at its next Hello.

## A node mirror image per target (qits-5049)

A target that keeps a git, artifacts or image mirror runs one mirror container. Its image is pinned for
the whole service by `MIRROR_NODE` in `internal/config/Dockerfile.pins`, name and version together:
`qits/qits-mirror-node-go`, the Go mirror. `qits/qits-mirror-node` was the Java mirror, which every
node left on 2026-12-27; a target can no longer be set to it. Two variables
override the line, each its own half: `QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE` the name (without a
registry host), `QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE_VERSION` the version. They are not checked: two
images never share a version, so set both to use another image than the line's.

A target may carry its own mirror image instead, so a mirror is tried on one target first:

- `PUT /system/api/targets/{id}/mirror-image` `{"nodeMirrorImage": "registry.qits.<domain>/qits/qits-mirror-node-go:<tag>"}`
  sets it (`qits targets mirror-image set --target <name> --image <ref>`); `DELETE` on the same path
  clears it (`qits targets mirror-image clear --target <name>`), and the target follows the service pin
  again. Roles and checks are the runner image's: only a tag of the Go mirror's repository on the
  service pin's registry (else 400), and only one the registry holds (422
  `MIRROR_IMAGE_NOT_IN_REGISTRY`, 503 `REGISTRY_UNAVAILABLE`). Each is a target audit row
  (`MIRROR_IMAGE_SET`, `MIRROR_IMAGE_CLEAR`) with who. A target still stored with a Java mirror image
  follows the service pin.
- The Target resource shows `nodeMirrorImage` (null when none) and the effective `nodeMirrorPin`
  `{version, image, source: TARGET|SERVICE}`. It says what the mirror is held to, not what runs: the
  runner's `nodeMirror` health check has `stamp` and `configuredStamp`, which are equal once it runs.
- **A change reaches a connected runner at once**, as `nodeMirror.image` of a new Ack; no lease is
  drained and the runner does not restart. A target without a connected runner takes it with the Ack of
  its next Hello. The runner (from 2026.1224.80916 on) pulls the image first and keeps the old mirror
  until it is there; then it waits for a moment in which no release step and no image build runs. After 2
  hours without one it drains the node: nothing new starts until what runs has ended, 10 minutes at most.
  Then it sends the routing back to the platform, replaces the container once and keeps its volumes.
  The wait itself holds nothing up (qits-5569; the runner's README, "Replacing the node mirror"). An Ack that
  names the image that runs replaces nothing. Workspaces and agents that read through the mirror are not
  waited for: a download of theirs may fail at the swap. An image that does not serve goes, the one before runs
  again, and the health check has `failedImage`.

## Resetting a node mirror (qits-5511)

`qits targets reset-mirror` raises a generation, which the runner gets with the next Ack. The runner interrupts
the releases that read the mirror, and waits for everything else (its README, "Resetting the node mirror").
The build or push of a release image ends first, for 60 minutes at most, and a publishing step for 10.
`mirrorResets.<git|artifacts|images>` of the Target says how far it is: `generation` is asked for, `applied` is
done, `waits` is why it is not done, with the containers. The last two come from the runner's `nodeMirror`
health check; while a reset is not done, the service asks for it every 30 seconds
(`internal/targets/mirrorresets.go`). A runner that does not say `waits` yet leaves it out.

## The prefix of the platform's Go modules (qits-4823)

`QITS_GO_MODULE_PREFIX` is what the platform's own Go modules start with, as the sources' `go.mod`
files carry it. Default `qits.<QITS_DOMAIN>`. Set it (the same in qits-artifacts-goservice and
qits-release-service) on a platform whose domain is not the sources'. Each target's Ack names it to
the runner (`nodeMirror.goModulePrefix`), and the node's artifacts mirror answers a hosted Go lookup
outside it with 404 itself. No address follows it. It must be `qits.` and a domain name; any other
value, a blank one too, stops the start. A changed value replaces the mirror container of
every node that has the artifacts mirror on, so set it before the first node.

## Image tags the registry keeps (qits-4786)

- **`GET /system/api/pins`** answers every runner image tag the registry gc must keep, for every
  stored target whatever its connection: its effective pin (`PINNED`) and the version its runner
  last reported (`RUNNING`), plus the service pin itself (`"service": true`). `image` is
  `<repo>/<image>` without the registry host. A runner reports no repository, so a running version
  other than its pin's is listed under both `qits/qits-system-runner-go` and the archived Java
  runner's `qits/qits-system-runner`, which a runner not yet upgraded off a Java version still
  runs. Roles: those of `GET /system/api/targets` (`qits:system` included, which
  qits-orchestrator's registry gc calls with).
- **It lists the node mirror's images too** (qits-5049): every target's effective mirror pin
  (`PINNED`), whether or not a mirror is on, and the service pin (`"service": true`). A runner does not
  report its mirror's version, so there is no `RUNNING` for one. qits-maintenance reads the same list
  and counts each version as deployed by the repository that publishes the image, so the mirror's pacts
  are among the deployed ones (qits-5095). Both readers refuse the whole answer for one malformed
  pin, so an image that is not `<repo>/<image>` and a tag is logged and left out.
- **`GET /system/api/pins/images-in-use`** (qits-5448) answers every tag and digest of the platform's registry that
  a container on a target uses, whoever started it: ad-hoc agents, the network-access companion, what a
  person runs. qits-orchestrator's registry gc keeps these too. Same roles. They are not in
  `GET /system/api/pins`, because qits-maintenance counts the versions there as deployed.
  - **How.** Every connected target is asked at the call, with a dry run of `GC_IMAGES`: the runner looks
    at every container of the node, and any runner with host cleanup (qits-4261) can answer. A stopped
    container counts as well, as it does in the host cleanup.
  - **A target that is not connected** counts with its last list (`LAST_KNOWN`, with `readAt`), however
    old, until the target is deleted. `target_images_in_use` holds it; every connected target is read
    every `QITS_SYSTEM_TARGETS_IMAGES_IN_USE_INTERVAL` (default `5m`), and at once when its runner connects,
    so after a restart of this service too.
  - **No answer is ever short.** A connected target that fails, is too old or does not answer within
    `QITS_SYSTEM_TARGETS_IMAGES_IN_USE_TIMEOUT` (default `60s`) makes the whole call a 503
    `IMAGES_IN_USE_UNREADABLE` that names it, and the gc then deletes nothing. So does a target that is
    not connected and never gave a list, for 24 hours after it was last seen. After that it is listed as
    `NEVER` and logged, and holds nothing up.
  - **Digests.** `pins` has the tags, `digests` the same images by digest: a container started by digest
    (each release lease's) has no tag on its node, and the tag of a running one may have moved in the
    registry. They are the image's `RepoDigests` and the digest in the container's own image reference.
    The registry may lack some of them (an index and the platform's manifest are two digests). A runner
    from before the digests names none; its images without a tag are only counted.
  - **Left out**: images of other registries, those pulled through ours (`hub`, `quay`, `redhat`), and
    images with neither a tag nor a digest on the target, which no pin can name; `unnamed` counts these
    per target.
- **A pin must be in the registry.** `PUT /system/api/targets/{id}/runner-image` first asks
  qits-artifacts for the image's tags (`GET /artifacts/api/repositories/{repo}/images/{image}/tags`,
  with this service's own token). A tag it does not hold answers 422 `RUNNER_IMAGE_NOT_IN_REGISTRY`;
  qits-artifacts unreachable or answering anything but 200 is 503 `REGISTRY_UNAVAILABLE`. Either
  way nothing is stored and no runner is told. A clear asks nothing. Configuration:
  `QITS_ARTIFACTS_URL` (default `https://registry.qits.<QITS_DOMAIN>/artifacts`).
- **A runner that pulls before it drains** (Hello capability `pullsBeforeDrain`) is not drained at a
  pin move: it is told to `Upgrade` and keeps serving (CONNECTED, slots as before) until it answers
  `{"type":"upgradeReady","version":"<v>"}` for the version it was told; only then is it drained
  (Ack slots 0). An `upgradeReady` for another version is ignored (the pending `Upgrade` is sent
  again). A runner without the capability is drained at once, as before. When the pin comes back to
  the version a runner runs while a rollover is pending, draining or not, it is told to `Upgrade` to
  its own version (the rollover called off) and serves. The pending rollover lives on the
  connection: a reconnect's Hello derives it anew.
