package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/controllerrole"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/deployd"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/httpserver"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/lifecycle"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/management"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/manifest"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/native"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/observe"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/protocol"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/scheduler"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/webadmin"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/webassets"
	"golang.org/x/sys/unix"
)

var version = "agent-vm-server/dev"

const installedManifestPath = "/opt/agent-vm-native/release-manifest.json"

type exitError struct {
	code    int
	cause   error
	emitted bool
}

func (err *exitError) Error() string { return err.cause.Error() }
func (err *exitError) Unwrap() error { return err.cause }

func main() {
	if err := run(os.Args[1:]); err != nil {
		var processExit *exitError
		if errors.As(err, &processExit) {
			if !processExit.emitted {
				fmt.Fprintln(os.Stderr, err)
			}
			os.Exit(processExit.code)
		}
		if control, ok := err.(*protocol.Error); ok {
			_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"ok": false, "protocol": protocol.Version, "error": control})
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "version" || args[0] == "--version" {
		fmt.Fprintln(os.Stdout, version)
		return nil
	}
	switch args[0] {
	case "recovery-capabilities":
		if len(args) != 1 {
			return errors.New("recovery-capabilities accepts no arguments")
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"attempted_destroy_start":        1,
			"maintenance_operation_recovery": 1,
			"requires_release_drain":         true,
		})
	case "initialize-state":
		return initializeState(args[1:])
	case "serve":
		return serve(args[1:])
	case "request":
		return request(args[1:])
	case "native-worker":
		return nativeWorker(args[1:])
	case "web":
		return web(args[1:])
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configPath := flags.String("config", "/etc/agent-vm-native/config.json", "configuration path")
	manifestPath := flags.String("manifest", installedManifestPath, "validated release manifest path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *manifestPath != installedManifestPath && *manifestPath != slotManifestPath(cfg.Slot) {
		return errors.New("manifest_invalid: serve requires the fixed installed or slot release manifest path")
	}
	release, err := manifest.LoadMetadata(*manifestPath)
	if err != nil {
		return err
	}
	// Local SQLite remains single-writer with the legacy bridge. Remote rqlite
	// is the shared blue-green authority and must not be guarded by one process
	// exclusive lock; lifecycle resources use named locks below instead.
	var authorityLock *native.AuthorityLock
	if !remoteStateDSN(cfg.StateDB) {
		authorityLock, err = native.AcquireLock(filepath.Join(filepath.Dir(cfg.StateDB), "authority.lock"), true, false)
		if err != nil {
			return err
		}
		defer authorityLock.Close()
	}
	store, err := state.Open(cfg.StateDB, cfg.AllowCreateDB)
	if err != nil {
		return err
	}
	defer store.Close()
	managementStateSupported := len(release.StateReads) > 0 && len(release.StateWrites) > 0
	lockDir := filepath.Join(cfg.StoragePath, "locks")
	if deployd.IsServerAccount(os.Geteuid()) {
		lockDir = deployd.ServerLockDir
		if cfg.Management.Upload.Enabled {
			cfg.Management.Upload.StagingPath = filepath.Join(deployd.ServerRuntimeHome, "image-staging")
		}
	}
	if cfg.Management.Enabled && !managementStateSupported {
		return errors.New("management_disabled: installed release does not declare management state compatibility")
	}
	if managementStateSupported {
		if err := store.EnsureManagementSchema(context.Background()); err != nil {
			return fmt.Errorf("initialize management schema: %w", err)
		}
		// SQLite is single-writer, but the staging directory is also shared by
		// the two resident services. Hold the same resource lock used by the
		// upload path before removing files left by a crashed peer.
		stagingLock, err := native.AcquireNamedLock(context.Background(), lockDir, "management-resource:image-staging")
		if err != nil {
			return fmt.Errorf("lock upload staging: %w", err)
		}
		// The staging directory is created here, under the same resource lock the
		// upload path takes, so the capacity probe and the write path never see a
		// missing directory or a directory the service account cannot use. The
		// account override above points it at runtime home on the live host, and
		// that directory is not provisioned by tmpfiles.
		if createErr := ensureUploadStagingDirectory(cfg.Management.Upload.StagingPath); createErr != nil {
			_ = stagingLock.Close()
			return fmt.Errorf("prepare upload staging: %w", createErr)
		}
		cleanupErr := webadmin.CleanupUploadStaging(cfg.Management.Upload.StagingPath)
		closeErr := stagingLock.Close()
		if cleanupErr != nil {
			return fmt.Errorf("clean upload staging: %w", cleanupErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close upload staging lock: %w", closeErr)
		}
		if err := store.SeedLegacyImage(context.Background(), cfg.ImageFingerprint); err != nil {
			return fmt.Errorf("initialize managed image catalog: %w", err)
		}
		capabilities, err := store.Capabilities(context.Background())
		if err != nil {
			return fmt.Errorf("read state capabilities: %w", err)
		}
		// State markers are records, not admission gates. A release that does not
		// declare every marker already present in the database still starts; the
		// mismatch is reported so an operator can judge the downgrade risk.
		declared := make(map[string]struct{}, len(release.StateReads)+len(release.StateWrites))
		for _, marker := range append(append([]string(nil), release.StateReads...), release.StateWrites...) {
			declared[marker] = struct{}{}
		}
		undeclared := make([]string, 0, len(capabilities))
		for _, capability := range capabilities {
			marker := capability.Name + "@" + strconv.FormatInt(capability.Version, 10)
			if _, ok := declared[marker]; !ok {
				undeclared = append(undeclared, marker)
			}
		}
		if len(undeclared) > 0 {
			slog.Warn("release does not declare state markers present in the database", "markers", undeclared, "release", release.ReleaseID)
		}
	}
	runner := native.NewRunner()
	incusOptions := native.ClientOptions{Profile: cfg.Profile, Network: cfg.Network, Pool: cfg.Pool, StoragePath: cfg.StoragePath}
	if os.Geteuid() != 0 {
		incusOptions.HostObservationSlot = cfg.Slot
	}
	guest := native.NewIncusClient(runner, cfg.Project, incusOptions)
	var snapshots *observe.SnapshotStore
	if cfg.MetricsDir != "" {
		snapshots = observe.NewSnapshotStore(cfg.MetricsDir)
	}
	var releaseMetadata *protocol.ReleaseMetadata
	if release.ReleaseID != "" {
		actions := make(map[string]protocol.ActionCompatibility, len(release.Actions))
		for action, item := range release.Actions {
			actions[action] = protocol.ActionCompatibility{
				Request:  protocol.Schema{Schema: item.Request.Schema, SemanticRevision: item.Request.SemanticRevision},
				Response: protocol.Schema{Schema: item.Response.Schema, SemanticRevision: item.Response.SemanticRevision},
				RequestWindow: protocol.CompatibilityWindow{
					SchemaMin: item.RequestWindow.SchemaMin, SchemaMax: item.RequestWindow.SchemaMax,
					SemanticMin: item.RequestWindow.SemanticMin, SemanticMax: item.RequestWindow.SemanticMax,
				},
				ResponseWindow: protocol.CompatibilityWindow{
					SchemaMin: item.ResponseWindow.SchemaMin, SchemaMax: item.ResponseWindow.SchemaMax,
					SemanticMin: item.ResponseWindow.SemanticMin, SemanticMax: item.ResponseWindow.SemanticMax,
				},
			}
		}
		releaseMetadata = &protocol.ReleaseMetadata{
			Version: release.Version, ReleaseID: release.ReleaseID, SourceRevision: release.SourceRevision, Protocol: release.Protocol,
			Transport: release.Transport, ManifestPresent: release.ManifestPresent, ArtifactsVerified: release.ArtifactsVerified,
			Actions: actions,
		}
	}
	service := lifecycle.New(store, cfg, lifecycle.Options{Guest: guest, Resident: true, Snapshots: snapshots, CPU: observe.NewCPUObserver(), Memory: observe.NewMemoryObserver(), Release: releaseMetadata, LockDir: lockDir})
	roleGate := controllerrole.New(cfg.Slot, time.Now)
	leaseCommit := func(commit func() error) error {
		err := roleGate.WithValid(commit)
		if errors.Is(err, controllerrole.ErrLeaseExpired) || errors.Is(err, controllerrole.ErrLeaseMismatch) {
			return protocol.NewError("state_unverified", "controller lease was lost during mutation", map[string]any{
				"outcome_verified": false,
				"phase":            "controller-lease",
				"cause":            err.Error(),
			})
		}
		return err
	}
	service.SetMutationGate(roleGate.Valid)
	service.SetMutationFence(roleGate.Changes)
	service.SetMutationCommit(leaseCommit)
	imageBackend := management.NewIncusImageBackend(guest, cfg.Management.Upload.StagingPath, cfg.RequiredGuestTools)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	managementOptions := management.Options{
		TrustedImageSourceIDs:  cfg.Management.TrustedImageSourceIDs,
		UploadMaxBytes:         cfg.Management.Upload.MaxBytes,
		UploadMinimumFreeBytes: cfg.Management.Upload.MinimumFreeBytes,
		AvailableImageStorageBytes: func() (int64, error) {
			return guest.StoragePoolAvailableBytes(context.Background())
		},
		ReserveImageStorage: func(size int64) (func(), error) {
			return service.ReservePhysicalStorage(context.Background(), size)
		},
		CurrentSystemVersion: func(ctx context.Context) (string, error) {
			epoch, err := store.StateEpoch(ctx)
			if err != nil {
				return "", err
			}
			return "system:" + epoch, nil
		},
		IsDraining: func(ctx context.Context) (bool, error) {
			return service.IsDraining(ctx)
		},
		Clock:            time.Now,
		Backend:          imageBackend,
		Actions:          &webadmin.LifecycleActions{Service: service, Store: store},
		OperationLockDir: lockDir,
	}
	if cfg.Management.Upload.Enabled {
		managementOptions.AvailableStagingBytes = func() (int64, error) {
			return availableStagingBytes(cfg.Management.Upload.StagingPath)
		}
	}
	var managementService *management.Service
	if cfg.Management.Enabled {
		managementService = management.New(store, managementOptions)
		managementService.SetMutationGate(roleGate.Valid)
		managementService.SetMutationFence(roleGate.Changes)
		managementService.SetMutationCommit(leaseCommit)
	}
	var authority *webadmin.Authority
	if cfg.Management.Enabled {
		var authorityErr error
		authority, authorityErr = webadmin.NewAuthority(webadmin.AuthorityOptions{
			Config: cfg.Management, Management: managementService, Lifecycle: service, Store: store, Snapshots: snapshots, ProductVersion: release.Version,
			HostResources: func(ctx context.Context) (native.HostResources, error) {
				result, err := native.ReadHostObservation(ctx, native.HostObservationRequest{Slot: cfg.Slot, Operation: "host-resources"})
				if err != nil {
					return native.HostResources{}, err
				}
				if result.Resources == nil {
					return native.HostResources{}, errors.New("host resources are missing")
				}
				return *result.Resources, nil
			},
		})
		if authorityErr != nil {
			return authorityErr
		}
		if err := webassets.Verify(); err != nil {
			return err
		}
		unified, unifiedErr := webadmin.NewUnifiedServer(webadmin.UnifiedOptions{
			Config: cfg.Management, Authority: authority, Lifecycle: service, Store: store,
			Snapshots: snapshots, ProductVersion: release.Version, Assets: webassets.Files,
		})
		if unifiedErr != nil {
			return unifiedErr
		}
		var app http.Handler = unified.Handler()
		go func() {
			if err := httpserver.ServeAppRole(ctx, cfg.Socket, service, snapshots, app, roleGate); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("unified control server stopped", "error", err)
				stop()
			}
		}()
	} else {
		go func() {
			if err := httpserver.ServeRole(ctx, cfg.Socket, service, snapshots, roleGate); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("control server stopped", "error", err)
				stop()
			}
		}()
	}
	var startup func(context.Context) error
	if managementService != nil {
		startup = managementService.RecoverPendingOperations
	}
	schedulerInstance := scheduler.NewWithStartup(service, roleGate, startup)
	if authority != nil {
		schedulerInstance.PressureSample = authority.RecordPublicPressureSample
	}
	slog.Info("agent vm control started", "socket", cfg.Socket, "database_backend", stateBackend(cfg.StateDB), "slot", cfg.Slot, "controller_lease", "fenced")
	return schedulerInstance.Run(ctx)
}

func stateBackend(value string) string {
	if remoteStateDSN(value) {
		return "rqlite"
	}
	return "sqlite"
}

func remoteStateDSN(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

func slotManifestPath(slot string) string {
	return filepath.Join("/var/lib/agent-vm-native/slots", slot, "release-manifest.json")
}

func web(args []string) error {
	_ = args
	return errors.New("management web command is retired; use agent-vm-server serve")
}

// ensureUploadStagingDirectory creates the configured staging directory with
// mode 0700 and verifies the private, service-owned contract the upload path
// requires. Callers hold the image-staging resource lock.
func ensureUploadStagingDirectory(path string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		return errors.New("upload staging path is not absolute")
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	// MkdirAll leaves an existing directory's mode alone and applies the umask
	// to a fresh one; pin the private mode the upload path verifies.
	if err := os.Chmod(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !ok || uint64(stat.Uid) != uint64(os.Geteuid()) {
		return errors.New("upload staging path is not a private directory owned by the service")
	}
	return nil
}

// availableStagingBytes probes the filesystem that backs the upload staging
// directory.
func availableStagingBytes(path string) (int64, error) {
	return availableStagingBytesFor(path, uint32(os.Geteuid()))
}

// availableStagingBytesFor resolves and measures the staging filesystem for an
// expected effective user. A missing staging directory is not a probe failure:
// startup creates it, but a configured path can also be provisioned later, and
// the capacity gate must stay reportable in the meantime. The probe still fails
// closed on a symlink, a non-directory, a directory owned by another user, or
// any probe error other than a missing path.
func availableStagingBytesFor(path string, euid uint32) (int64, error) {
	target, err := stagingFilesystemTarget(path, euid)
	if err != nil {
		return 0, err
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(target, &stat); err != nil {
		return 0, err
	}
	if stat.Bavail < 0 || stat.Bsize < 0 || uint64(stat.Bavail) > uint64(^uint64(0))/uint64(stat.Bsize) {
		return 0, errors.New("staging capacity is out of range")
	}
	bytes := uint64(stat.Bavail) * uint64(stat.Bsize)
	if bytes > uint64(^uint64(0)>>1) {
		return 0, errors.New("staging capacity exceeds int64")
	}
	return int64(bytes), nil
}

// stagingFilesystemTarget returns the existing directory whose filesystem
// backs path. The staging directory itself must be a real directory owned by
// the effective user. When it is missing, the nearest existing ancestor is used
// instead; each existing component that is inspected must be a real directory,
// so a planted symlink or file still fails closed. Ancestor ownership is not
// required because a readable ancestor's capacity is a filesystem property,
// not a substitute for the write path's own ownership check.
func stagingFilesystemTarget(path string, euid uint32) (string, error) {
	if path == "" {
		return "", errors.New("staging path is empty")
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("staging path is not absolute")
	}
	expected := filepath.Clean(path)
	for target := expected; ; {
		info, err := os.Lstat(target)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return "", fmt.Errorf("staging path %s is not a directory", target)
			}
			if target == expected {
				stat, ok := info.Sys().(*syscall.Stat_t)
				if !ok || uint64(stat.Uid) != uint64(euid) {
					return "", fmt.Errorf("staging path %s is not owned by the service account", target)
				}
			}
			return target, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(target)
		if parent == target {
			return "", err
		}
		target = parent
	}
}

func request(args []string) error {
	flags := flag.NewFlagSet("request", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	socket := flags.String("socket", "/run/agent-vm-native/control.sock", "control socket")
	timeout := flags.Duration("timeout", 240*time.Second, "transport timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(os.Stdin, 2*1024*1024+1))
	if err != nil {
		return err
	}
	if len(body) > 2*1024*1024 {
		control := protocol.NewError("request_too_large", "request body exceeds the limit", nil)
		payload, _ := json.Marshal(map[string]any{"ok": false, "protocol": protocol.Version, "error": control})
		_, _ = os.Stderr.Write(append(payload, '\n'))
		return &exitError{code: 2, cause: control, emitted: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	response, status, exitCode, err := httpserver.RequestWithExitCode(ctx, *socket, body)
	if err != nil {
		return &exitError{code: 3, cause: err}
	}
	if exitCode != 0 {
		_, _ = os.Stderr.Write(response)
		if len(response) == 0 || response[len(response)-1] != '\n' {
			_, _ = os.Stderr.Write([]byte("\n"))
		}
		return &exitError{code: exitCode, cause: fmt.Errorf("control request returned HTTP %d", status), emitted: true}
	}
	_, _ = os.Stdout.Write(response)
	if len(response) == 0 || response[len(response)-1] != '\n' {
		_, _ = os.Stdout.Write([]byte("\n"))
	}
	if status >= 400 {
		return &exitError{code: 3, cause: fmt.Errorf("successful control response returned HTTP %d", status)}
	}
	return nil
}

func nativeWorker(args []string) error {
	flags := flag.NewFlagSet("native-worker", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	timeout := flags.Duration("timeout", 300*time.Second, "worker timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	command := flags.Args()
	if len(command) > 0 && command[0] == "--" {
		command = command[1:]
	}
	if len(command) == 0 {
		return errors.New("native-worker requires an argv after --")
	}
	runner := native.NewRunner()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 64*1024))
	if err != nil {
		return err
	}
	result, runErr := runner.Run(ctx, command, input)
	_, _ = os.Stdout.Write(result.Stdout)
	_, _ = os.Stderr.Write(result.Stderr)
	if runErr != nil {
		return runErr
	}
	return nil
}
