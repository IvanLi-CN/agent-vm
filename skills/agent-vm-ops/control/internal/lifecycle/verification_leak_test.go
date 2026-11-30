package lifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
)

// fakeIncus models the subset of the Incus CLI that verification and its sweep
// touch, with one deliberate defect: the first delete of a verification
// instance fails. That is exactly issue #157's shape — a check whose deferred
// cleanup never succeeded — and it lets the real IncusClient prove the reclaim
// path end to end instead of only against a Go double.
const fakeIncus = `#!/bin/sh
set -eu
state="$FAKE_INCUS_STATE"
instances="$state/instances"
[ -f "$instances" ] || : > "$instances"
if [ "${1:-}" = "--project" ]; then shift 2; fi
command="${1:-}"
if [ $# -gt 0 ]; then shift; fi
case "$command" in
init)
  image="$1"; name="$2"; shift 2
  marker=""; ephemeral=false
  for arg in "$@"; do
    case "$arg" in
    --ephemeral) ephemeral=true ;;
    user.agent-vm.image-check=*) marker="${arg#user.agent-vm.image-check=}" ;;
    esac
  done
  printf '%s|%s|%s|%s\n' "$name" "$marker" "$ephemeral" "$FAKE_INCUS_CREATED_AT" >> "$instances"
  ;;
config)
  ;;
start)
  ;;
exec)
  printf 'runtime=true\nsync_tool=true\nguest_ready=true\n'
  ;;
delete)
  name="$1"
  case "$name" in
  agent-vm-image-check-*)
    if [ ! -f "$state/cleanup-failed" ]; then
      : > "$state/cleanup-failed"
      echo "Error: cleanup transport failed" >&2
      exit 1
    fi
    ;;
  esac
  awk -F '[|]' -v n="$name" '$1 != n' "$instances" > "$instances.next"
  mv "$instances.next" "$instances"
  ;;
query)
  path="$1"
  case "$path" in
  /1.0/profiles/*) printf '%s\n' '{"config":{}}' ;;
  /1.0/instances\?*)
    printf '['
    first=1
    while IFS='|' read -r name marker ephemeral created; do
      [ -n "$name" ] || continue
      [ "$first" = 1 ] || printf ','
      first=0
      printf '{"name":"%s","status":"Running","created_at":"%s","ephemeral":%s,"config":{"user.agent-vm.image-check":"%s"}}' "$name" "$created" "$ephemeral" "$marker"
    done < "$instances"
    printf ']\n'
    ;;
  /1.0/instances/*)
    name=${path#/1.0/instances/}
    name=${name%%\?*}
    marker=$(awk -F '[|]' -v n="$name" '$1 == n {print $2}' "$instances")
    printf '{"config":{"user.agent-vm.image-check":"%s"},"devices":{},"expanded_devices":{}}\n' "$marker"
    ;;
  esac
  ;;
esac
`

func newFakeIncusClient(t *testing.T) *native.IncusClient {
	t.Helper()
	binDir := t.TempDir()
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(fakeIncus), 0o755); err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_INCUS_STATE", stateDir)
	t.Setenv("FAKE_INCUS_CREATED_AT", createdAt)
	return native.NewIncusClient(native.NewRunner(), "agents", native.ClientOptions{Profile: "default", Pool: "pool"})
}

// TestVerificationCleanupFailureLeavesARecoverableInstance reproduces issue
// #157 through the real IncusClient: the deferred delete fails, the instance
// survives, it stays attributable, and the maintenance sweep reclaims it.
func TestVerificationCleanupFailureLeavesARecoverableInstance(t *testing.T) {
	client := newFakeIncusClient(t)
	ctx := context.Background()
	fingerprint := strings.Repeat("a", 64)

	if _, err := client.VerifyImage(ctx, fingerprint, []string{"bun"}); err == nil {
		t.Fatal("the failed verification cleanup was not reported")
	} else {
		var uncertain *native.UncertainError
		if !errors.As(err, &uncertain) {
			t.Fatalf("cleanup failure = %v, want UncertainError", err)
		}
	}

	leaked, err := client.ScanVerificationInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaked.Candidates) != 1 || leaked.Candidates[0].Fingerprint != fingerprint {
		t.Fatalf("the leaked instance is not attributable: %#v", leaked)
	}
	if leaked.Candidates[0].CreatedAt.IsZero() {
		t.Fatal("the leaked instance has no observable age")
	}

	cfg := config.Defaults()
	cfg.Project = "agents"
	service := New(nil, cfg, Options{Guest: client, LockDir: t.TempDir()})
	if reclaimed := service.sweepVerificationInstances(ctx, time.Now().UTC()); reclaimed != 1 {
		t.Fatalf("reclaimed = %d, want 1", reclaimed)
	}

	after, err := client.ScanVerificationInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Candidates) != 0 || len(after.Unattributed) != 0 {
		t.Fatalf("the leak survived the sweep: %#v", after)
	}
}

// TestVerificationCleanupSucceedsWithoutTheSweep pins the ordinary path: a
// healthy delete leaves nothing for the sweep to find.
func TestVerificationCleanupSucceedsWithoutTheSweep(t *testing.T) {
	client := newFakeIncusClient(t)
	stateDir := os.Getenv("FAKE_INCUS_STATE")
	// Pre-consume the one injected failure so this check exercises the healthy
	// delete path.
	if err := os.WriteFile(filepath.Join(stateDir, "cleanup-failed"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := client.VerifyImage(ctx, strings.Repeat("b", 64), []string{"bun"}); err != nil {
		t.Fatalf("healthy verification failed: %v", err)
	}
	scan, err := client.ScanVerificationInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Candidates) != 0 || len(scan.Unattributed) != 0 {
		t.Fatalf("a successful check left instances behind: %#v", scan)
	}
}
