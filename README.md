# Agent VM

Agent VM is the source repository for the reusable client, Go control service,
release tooling and operational contracts for low-cost nested Incus system
containers. It is the extracted canonical source for Agent VM work; it does not
depend on `agent-toolkit` at runtime.

The initial standalone snapshot is based on the merged Agent VM implementation
at `2651fc8a8d32eaa611027fc04aa7908843639222` from `agent-toolkit`.

## Architecture

The [system architecture](docs/architecture/system.md) is the single architecture source of truth for two complete blue-green Agent VM service slots behind one project-owned Caddy entry point and shared rqlite state. It identifies the parts that are not yet implemented. Agent VM uses Incus system containers and does not require KVM or `/dev/kvm`.

## Layout

- `skills/agent-vm/` contains the local client and source-sync behavior.
- `skills/agent-vm-ops/` contains the Go control service, compatibility bridge,
  release tools, systemd assets and operations Skill.
- `docs/specs/agent-vm/` contains the public behavior and protocol contracts.
- `docs/adr/` contains the accepted lifecycle, transport, recovery and runtime
  decisions.
- `brand/` contains the Logo sources, the brand sheet and the published 4:5
  posters in light and dark, English and Chinese.

See the [documentation guide](docs/README.md) for architecture, specifications, decisions and operations.

For a first session, read the [quickstart](docs/usage/quickstart.md), then [connections](docs/usage/connections.md) and [daily workflows](docs/usage/workflows.md). Maintainers can use the [console guide](docs/usage/console.md), [image guide](docs/usage/images.md) and [troubleshooting guide](docs/usage/troubleshooting.md). The project-level product requirements live in [PRODUCT.md](PRODUCT.md); the complete publication and exclusion inventory is [docs/DOCUMENTATION-INDEX.md](docs/DOCUMENTATION-INDEX.md).

## Management console design

The built-in Web management console targets managed images and existing Agent
session VMs, with controlled maintenance and audit. The approved first-release
contract fixes five pages, `zh-CN`/`en` localization, the authenticated
same-origin `/api/v1` boundary, the opaque machine-Token `/agent/v1/control`
API, conservative SQLite-to-rqlite migration, image migration, and package
rollback compatibility.

Read [PRODUCT.md](PRODUCT.md) for product boundaries, [DESIGN.md](DESIGN.md) for the selected workbench baseline, and the [Web surface brief](.impeccable/surfaces/web.md) for task flows. The [management contract](docs/specs/agent-vm/contracts/management-api.md), [Token API](docs/specs/agent-vm/contracts/token-api.md), [Agent API](docs/specs/agent-vm/contracts/agent-api.md), [OpenAPI document](docs/specs/agent-vm/contracts/management-api.yaml), and its synthetic examples define the shared frontend/backend API and state-compatibility boundary. The [decision memo](docs/proposals/agent-vm-web-console.md) records historical product research; the active security choice is [ADR 0043](docs/adr/0043-agent-vm-unified-service-security-boundary.md).

### Web Demo

The repository also ships an independent, static-safe Demo build at the origin
root. It reuses the five management pages and route suffixes but runs only
against an in-memory model. The inspector can switch normal, capacity/data
fault, conflict/unknown-outcome, and empty scenarios; simulated identity,
network, and data settings are shareable as `demo`/`d_*` query parameters.
Demo mutations never call `/api/v1`, never read upload files, and are reset on
refresh. A failed Demo bootstrap stops before rendering the console. This is a
review and documentation surface, not a production-management deployment.

The Inspector UX/UI contract is documented in
[`docs/specs/agent-vm/contracts/web-demo-inspector.md`](docs/specs/agent-vm/contracts/web-demo-inspector.md).
Its interactive controls use the checked-in shadcn/ui baseline declared by
[`web/components.json`](web/components.json) and implemented under
`web/src/components/ui`; normal click, context-menu/long-press, and the
panel-level floating drag-handle behavior are intentionally separate contracts.

Build and preview it with:

```bash
bun run build:demo
bun run preview:demo
```

GitHub Actions builds a single Demo artifact and deploys it to EdgeOne Makers
from `main`. Pull requests build the artifact without deployment credentials.
Configure the `EDGEONE_API_TOKEN` repository secret, the `EDGEONE_PROJECT_NAME`
repository variable as `agent-vm-demo`, and `EDGEONE_PROJECT_ID` as the existing
Makers project ID before enabling the production workflow.
The existing Makers project must support direct-upload deployments.
The workflow also supports a manual run on `main`; do not upload builds from a local machine.
The artifact includes `web/edgeone.json`, which provides SPA fallback for paths
such as `/images` while serving existing assets normally.
The formal build remains `bun run build:web` and
uses the configured real management API boundary.

## Local validation

```bash
bun install --frozen-lockfile
bun run check
bun run test:web
bun run test:e2e
bun run react-doctor:web:staged
bun run test:repo
bun run test:skills
go -C skills/agent-vm-ops/control test -count=1 ./...
go -C skills/agent-vm-ops/control vet ./...
```

Linux native and nested-Incus acceptance requires a session-owned Agent VM and
an explicitly authorized isolated control environment. GitHub Actions runs
portable Bun/Python checks, Go tests, Go vet, Linux cross-builds and Linux race
tests; it does not claim real Incus or systemd acceptance.

Deployment configuration, credentials, host addresses, Incus inventories,
state databases and rendered observability files remain outside this repository.
