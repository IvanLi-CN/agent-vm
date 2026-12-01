package native

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// A verification container is attributable only when its name prefix and its
// ownership marker agree and the marker names a real image fingerprint. Either
// signal alone is treated as an unrelated or corrupted instance, never as
// something this plane may delete.
const (
	verificationInstancePrefix = "agent-vm-image-check-"
	verificationMarkerKey      = "user.agent-vm.image-check"
)

// VerificationInstance is one surviving image verification container.
type VerificationInstance struct {
	Name        string
	Fingerprint string
	Status      string
	CreatedAt   time.Time
}

// VerificationScan separates instances this plane can prove it owns from
// instances that only resemble a verification container. The sweep reclaims
// the former and reports the latter.
type VerificationScan struct {
	Candidates   []VerificationInstance
	Unattributed []string
}

// VerificationInventory exposes leftover verification containers so a bounded
// maintenance sweep can reclaim them after a failed deferred delete.
type VerificationInventory interface {
	ScanVerificationInstances(context.Context) (VerificationScan, error)
}

// InitVerification copies only namespace-related settings from the configured
// lifecycle profile. It never inherits its devices, mounts or network access.
//
// The instance is created ephemeral so Incus reclaims it on stop, and carries
// an ownership marker so an instance that outlives its check stays
// attributable even when the deferred delete never succeeded.
func (c *IncusClient) InitVerification(ctx context.Context, image, name string) error {
	if !imageFingerprintPattern.MatchString(image) {
		return errors.New("invalid verification image fingerprint")
	}
	profile := c.Profile
	if profile == "" {
		profile = "default"
	}
	value, err := c.jsonQuery(ctx, "/1.0/profiles/"+url.PathEscape(profile), c.Project)
	if err != nil {
		return fmt.Errorf("read verification runtime profile: %w", err)
	}
	settings, ok := value["config"].(map[string]any)
	if !ok {
		return errors.New("verification runtime profile has no config object")
	}
	args := []string{"init", image, name, "--no-profiles", "--ephemeral"}
	if c.Pool != "" {
		args = append(args, "--storage", c.Pool)
	}
	args = append(args, "--config", "boot.autostart=false", "--config", verificationMarkerKey+"="+image)
	for _, key := range []string{"security.privileged", "security.nesting", "security.idmap.base", "security.idmap.size", "security.idmap.isolated", "security.syscalls.intercept.mknod", "security.syscalls.intercept.setxattr"} {
		if value, exists := settings[key]; exists {
			text, ok := value.(string)
			if !ok {
				return fmt.Errorf("verification runtime profile %s must be a string", key)
			}
			args = append(args, "--config", key+"="+text)
		} else if key == "security.privileged" || key == "security.nesting" {
			args = append(args, "--config", key+"=false")
		}
	}
	return c.run(ctx, args...)
}

func (c *IncusClient) VerifyImage(ctx context.Context, fingerprint string, requiredTools []string) (verification ImageVerification, returnErr error) {
	if !imageFingerprintPattern.MatchString(fingerprint) {
		return ImageVerification{}, errors.New("invalid image fingerprint")
	}
	name, err := verificationInstanceName()
	if err != nil {
		return ImageVerification{}, err
	}
	cleanup := func() error {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := c.Delete(cleanupCtx, name)
		if err != nil && (IsNotFound(err, name, c.Project) || IsInstanceGone(err, name)) {
			return nil
		}
		return err
	}
	defer func() {
		if cleanupErr := cleanup(); cleanupErr != nil {
			if returnErr == nil {
				returnErr = &UncertainError{Cause: cleanupErr}
				return
			}
			returnErr = &UncertainError{Cause: errors.Join(returnErr, cleanupErr)}
		}
	}()
	verifyCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := c.InitVerification(verifyCtx, fingerprint, name); err != nil {
		return ImageVerification{}, &UncertainError{Cause: err}
	}
	for _, limit := range []struct{ key, value string }{
		{key: "limits.cpu", value: "1"},
		{key: "limits.memory", value: "512MiB"},
		{key: "limits.processes", value: "256"},
	} {
		if err := c.ConfigSet(verifyCtx, name, limit.key, limit.value); err != nil {
			return ImageVerification{}, &UncertainError{Cause: err}
		}
	}
	if err := c.DeviceSet(verifyCtx, name, "root", "size", "8GiB"); err != nil {
		return ImageVerification{}, &UncertainError{Cause: err}
	}
	if err := c.Start(verifyCtx, name); err != nil {
		return ImageVerification{}, &UncertainError{Cause: err}
	}
	tools := uniqueVerificationTools(requiredTools)
	probeArgs := []string{"sh", "-c", verificationScript, "agent-vm-image-check"}
	probeArgs = append(probeArgs, tools...)
	result, err := c.Exec(verifyCtx, name, probeArgs, nil)
	if err != nil {
		return ImageVerification{}, &UncertainError{Cause: err}
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(result.Stdout), "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found || (value != "true" && value != "false") {
			continue
		}
		seen[key] = true
		switch key {
		case "runtime":
			verification.Runtime = value == "true"
		case "sync_tool":
			verification.SyncTool = value == "true"
		case "guest_ready":
			verification.GuestReady = value == "true"
		}
	}
	if !seen["runtime"] || !seen["sync_tool"] || !seen["guest_ready"] {
		return ImageVerification{}, &UncertainError{Cause: errors.New("image verification output is incomplete")}
	}
	return verification, nil
}

// ScanVerificationInstances lists verification containers that this plane can
// prove it owns. A broken inventory is an error rather than a partial result:
// a short list would read as "everything else is gone".
func (c *IncusClient) ScanVerificationInstances(ctx context.Context) (VerificationScan, error) {
	raw, err := c.queryList(ctx, "/1.0/instances?recursion=2", c.Project)
	if err != nil {
		return VerificationScan{}, err
	}
	scan := VerificationScan{}
	for _, item := range raw {
		instance, ok := item.(map[string]any)
		if !ok {
			return VerificationScan{}, errors.New("incus instance inventory is malformed")
		}
		name, ok := instance["name"].(string)
		if !ok || name == "" {
			return VerificationScan{}, errors.New("incus instance inventory has no usable name")
		}
		config, ok := instance["config"].(map[string]any)
		if !ok {
			return VerificationScan{}, fmt.Errorf("incus instance %s has no config object", name)
		}
		value, marked := config[verificationMarkerKey]
		prefixed := strings.HasPrefix(name, verificationInstancePrefix)
		if !marked && !prefixed {
			continue
		}
		fingerprint, isString := value.(string)
		if !prefixed || !marked || !isString || !imageFingerprintPattern.MatchString(fingerprint) {
			scan.Unattributed = append(scan.Unattributed, name)
			continue
		}
		status, _ := instance["status"].(string)
		// created_at is the only evidence of how long the instance has outlived
		// its check, so an unreadable one must not become an unlimited-age
		// deletion candidate.
		created, _ := instance["created_at"].(string)
		createdAt, parseErr := time.Parse(time.RFC3339Nano, created)
		if parseErr != nil {
			scan.Unattributed = append(scan.Unattributed, name)
			continue
		}
		scan.Candidates = append(scan.Candidates, VerificationInstance{Name: name, Fingerprint: fingerprint, Status: status, CreatedAt: createdAt})
	}
	sort.Slice(scan.Candidates, func(i, j int) bool { return scan.Candidates[i].Name < scan.Candidates[j].Name })
	sort.Strings(scan.Unattributed)
	return scan, nil
}

func verificationInstanceName() (string, error) {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	return verificationInstancePrefix + hex.EncodeToString(suffix[:]), nil
}

func uniqueVerificationTools(values []string) []string {
	result := []string{"bun", "rsync"}
	seen := map[string]struct{}{"bun": {}, "rsync": {}}
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

const verificationScript = `set -eu
runtime=false
sync_tool=false
guest_ready=true
missing=false
for tool in "$@"; do
  if command -v "$tool" >/dev/null 2>&1; then
    if [ "$tool" = "bun" ]; then runtime=true; fi
    if [ "$tool" = "rsync" ]; then sync_tool=true; fi
  else
    missing=true
  fi
done
printf 'runtime=%s\n' "$runtime"
printf 'sync_tool=%s\n' "$sync_tool"
if [ "$missing" = true ]; then guest_ready=false; fi
printf 'guest_ready=%s\n' "$guest_ready"`
