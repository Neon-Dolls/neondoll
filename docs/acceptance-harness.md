# Acceptance harness

Run the current behavioral acceptance profile from a repository checkout:

```sh
make acceptance PROFILE=core5
```

Run the cross-repository profile with the pinned Shell Body checkout:

```sh
git clone https://github.com/Neon-Dolls/neondoll-shellbody.git /tmp/neondoll-shellbody
git -C /tmp/neondoll-shellbody checkout --detach fb1ff409396776b38776e98d396c61d9bbd58a4c
make acceptance-external PROFILE=core5 SHELLBODY_SOURCE=/tmp/neondoll-shellbody
```

External mode fails when the checkout is missing or not at the pinned
revision. It never substitutes the simulated M1 Body. Developers may provide
an independently built executable with `SHELLBODY_BINARY`; in that workflow
`SHELLBODY_REVISION` is the operator's explicit artifact attestation. CI
always builds from the pinned checkout.

The command prints one result per scenario, exits nonzero when any required
scenario fails or is skipped, and writes `acceptance-report.json`. Set
`ACCEPTANCE_REPORT` to choose another path. Unknown profiles fail explicitly.

## Combined and daemon acceptance (Linux)

Using the same pinned Shell Body checkout as above, run from the Core checkout
you want to test:

```sh
TMPDIR=/tmp make acceptance-shellbody-combined SHELLBODY_SOURCE=/tmp/neondoll-shellbody
```

Use clean checkouts, Go 1.25+, Python 3, and a short absolute `TMPDIR` to stay
within the Unix socket path limit. Run on an isolated host or with WireGuard
UDP port 51820 free. The target
builds `neondolld` with `-tags=acceptance` and `neondollctl` from the current
Core checkout, and builds `neondoll-shellbody` from the pinned checkout. It
runs `TestCombinedTerminalExecutionRecovery`,
`TestDaemonLocalChatDetachesAndResumes`, and `TestDaemonChatAcrossProcessRestart`
directly in Shell Body's
[`test/deploy/combined` harness](https://github.com/Neon-Dolls/neondoll-shellbody/tree/fb1ff409396776b38776e98d396c61d9bbd58a4c/test/deploy/combined).
The `resume` subtest verifies the same Body and Session IDs after a daemon restart.
`refusal_then_replacement` verifies that `/new` restores chat on the same
authenticated connection while authorized execution continues, and that the
replacement Session resumes on a further restart.
An ephemeral Go overlay sets the daemon tests' hard-coded expected Core SHA
to the current Core checkout. This leaves the pinned checkout untouched and
keeps its clean-build and revision assertions on both Core binaries intact.
The target fails if a prerequisite is missing or any of the three tests or
either named restart subtest is missing, skipped, or fails. CI runs this
separately from the seven-scenario external profile.

## Structure

Profiles are ordered declarations of required scenario identifiers. They do
not copy scenario implementations. The initial `core5` profile contains:

1. `conversation`
2. `authorized-execution`
3. `autonomous-communication`

External mode appends, without replacing those scenarios:

4. `shellbody-authenticated-connection`
5. `shellbody-remote-execution`
6. `shellbody-connection-recovery`
7. `shellbody-interrupted-execution`

The interruption scenario runs the real Body in `--serve-core5` mode. It
uses the Guard to start a known child, drops only the authenticated WebSocket,
and checks child reaping, re-advertisement under the enrolled identity on a
new session, and a fresh correlated result. A per-request file records every
start of the interrupted command, even if no result is returned.

Scenarios drive small participant implementations through production Core
interfaces. The runner deliberately has no generic plugin or protocol layer;
future profiles can select these scenarios and add new ones. Each JSON result
records participant kind, whether it was real or simulated, and the boundary
used. A failure does not prevent later scenarios from running, so the report
retains useful diagnostic coverage.

The report records the tested Core Git revision. Cross-repository runs may set
comma-separated component revisions, for example:

```sh
ACCEPTANCE_EXTERNAL_REVISIONS='shellbody=abc123,telegram=def456' \
  make acceptance PROFILE=core5
```

No external revisions are claimed by the default Core 5 profile because it
does not check out or execute external repositories.

## Core 5 boundaries

`conversation` uses a real SQLite Core store, runtime Session services,
ExternalIdentity resolution, Gateway Host/Ingress, Interaction Router,
Context Builder, and unified cognitive execution. Its Gateway adapter and
inference provider are deterministic in-process participants implementing the
production interfaces.

`authorized-execution` uses the production Body Registry, Body Guard,
ToolExecutor, resolver/coordinator, and shared CognitiveExecution loop. The
Body is a deterministic in-process implementation of the production Body
contract; it is not Doll Link or Shell Body process coverage.

`autonomous-communication` establishes a participant through trusted Gateway
ingress, starts cognition through `EnterPulseWake`, discovers the principal
through `core.communication__list_peers`, sends through
`core.communication__send_text`, and observes the canonical durable
SessionEvent at the Gateway adapter. Gateway and inference are deterministic
in-process participants.

The Shell Body scenarios build and launch the independently versioned
`neondoll-shellbody` executable. Core runs in-process but uses its production
Enrollment service, invitation authorization, Ed25519 Body authenticator,
Doll Link WebSocket server, RemoteRegistrar, Registry, and Body Guard. The
Shell Body enrolls through Core identity discovery and a real single-use
invitation, then authenticates and advertises `process/run` over the loopback
WebSocket transport.

Remote execution uses a harness-owned fixed `printf` invocation; no model or
external input supplies shell content. A separate deny-by-default Guard probe
uses a file marker to prove denied execution never reaches the Body. Recovery
interrupts and reaps the process, observes the registered capability become
unavailable, restarts from the same state directory, and executes again under
the same enrolled Body identity.

Child output is retained only in a bounded diagnostic buffer and appears in a
failure reason only as a short tail. Enrollment secrets and private keys are
never copied into reports. Every scenario uses dynamic loopback ports and
temporary state, signals children during cleanup, then kills and reaps them if
graceful termination exceeds its bound.

These are integration-level acceptance scenarios, not fully black-box daemon
E2E tests. The external Body is a real independent process, while Core remains
an in-process runtime and is labeled that way in JSON. They use no test-only
authorization or identity bypass. Temporary stores are removed and runtime
shutdown is invoked after every scenario.

## External Telegram WASM acceptance

The Telegram profile builds the independently versioned TinyGo guest and loads
it through Core's production Wazero Extension Manager. Telegram itself is
represented only by a local TLS Bot API fixture; it supplies raw `getUpdates`
responses and observes real `sendMessage` requests. It never injects normalized
Core events.

```sh
git clone https://github.com/dividebyzero/neondoll-gateway-telegram.git ../neondoll-gateway-telegram
git -C ../neondoll-gateway-telegram checkout b38fa7e2932aa38cc546fc7f1e8169e989d6a3cb
make acceptance-telegram PROFILE=core5 \
  TELEGRAM_GATEWAY_SOURCE="$PWD/../neondoll-gateway-telegram" \
  ACCEPTANCE_REPORT=acceptance-telegram-report.json
```

TinyGo 0.39.0 is the tested compiler. `TELEGRAM_GATEWAY_WASM` may name a
prebuilt artifact, but the pinned source checkout remains mandatory and its
Git revision is verified. Missing source, revision mismatch, build failure,
invalid WASM, initialization failure, or a missing Bot API delivery is a
scenario failure; there is no Go-adapter fallback.

The suite adds `telegram-wasm-inbound-conversation`,
`telegram-wasm-autonomous-outbound`, and
`telegram-wasm-permission-interaction`. Together they exercise raw Telegram
updates, trusted identity resolution, Interaction Sessions, Pulse cognition,
peer discovery, durable SessionEvent delivery, Owner decisions, and permission
continuation through the real ABI v2 guest. The permission scenario separately
proves that a non-Owner Telegram participant cannot approve or execute the
protected action.

The JSON report labels the Gateway as `real-wasm`, Core as a real in-process
production-service composition, deterministic inference where used, and the
Telegram platform as simulated. It contains neither the ephemeral bot token
nor TLS material. Shell Body and Telegram external suites are independent, so
each external repository can be tested without checking out the other.

## Lifecycle and restart acceptance

Run the restart profile independently with the same pinned Shell Body used by
M2:

```sh
make acceptance-lifecycle PROFILE=core5 \
  SHELLBODY_SOURCE="$PWD/../neondoll-shellbody" \
  ACCEPTANCE_REPORT=acceptance-lifecycle-report.json
```

The lifecycle report adds a `lifecycle` object to each scenario containing the
restart type, actual process boundary, durable state expected to be recovered,
and the observable outcome. A failed scenario retains this description but is
still reported as failed; a recovered row is never equated with an operational
resume.

Core 5 durability boundaries exercised here are:

- Doll state, identity, intentions, Body enrollment/credentials, Interaction
  Sessions, participant bindings, permission requests and continuations, and
  SessionEvent deliveries are durable.
- Cognitive Run objects, providers, registries, live transports, Gateway
  adapters, schedulers, and execution objects are intentionally process-local
  and are reconstructed rather than persisted.
- `lifecycle-durable-doll-identity` and
  `lifecycle-shellbody-core-restart` terminate and relaunch a real
  `neondolld` executable over the same data directory. The latter leaves the
  independently running Shell Body to reconnect and proves post-restart
  execution through authenticated Doll Link.
- intention, permission, and communication scenarios close the SQLite Store
  and discard every relevant Core service before creating a fresh production
  composition. Their report boundary is explicitly `in-process`; they are not
  described as daemon-process E2E tests. The intention scenario drives the
  production Pulse lifecycle tick and the permission scenario constructs the
  production Gateway runtime; neither calls `Scheduler.EnterWake` or
  `ToolExecutor.HandlePermissionResolution` directly.

## Remaining acceptance gaps

- Add a separate real-daemon Core driver; current Shell Body evidence uses the
  production in-process Core runtime rather than a `neondolld` process. The
  lifecycle profile now supplies this boundary for identity and reconnect;
  general interaction coverage still uses the in-process composition.
- Add an embedded-device profile only when that participant is required.
- Add restart/recall scenarios for Core 6 memory providers through observable
  behavior. The harness does not inspect SQLite or assume a memory-provider
  storage layout.

External drivers should replace only the simulated participant at the same
production boundary. Revisions must be pinned and recorded; a mock must never
be relabeled as cross-repository compatibility evidence.
