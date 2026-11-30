package native

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestOwnershipObservationDoesNotClaimMutationWorkerOrUnfenceStop(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte("#!/bin/sh\nprintf '%s\\n' '{\"config\":{\"user.agent-vm.managed\":\"native-v1\"}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	client := NewIncusClient(NewRunner(), "agents")
	blocked := errors.New("pending worker barrier")
	recorder := &blockingWorkerRecorder{err: blocked}
	ctx := WithWorkerRecorder(context.Background(), "maintenance", recorder)
	if _, err := client.ObserveConfig(ctx, "instance-target"); err != nil {
		t.Fatal(err)
	}
	if len(recorder.started) != 0 || len(recorder.finished) != 0 {
		t.Fatal("read-only probe replaced mutation worker evidence")
	}
	if err := client.Stop(ctx, "instance-target"); !errors.Is(err, blocked) {
		t.Fatalf("observation unfenced a mutation: %v", err)
	}
}

func TestIncusInitUsesSystemContainerArguments(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)

	client := NewIncusClient(NewRunner(), "agents", ClientOptions{
		Profile: "agent-vm",
		Network: "agentsbr0",
		Pool:    "agents",
	})
	if err := client.Init(context.Background(), "images:debian/13", "container-check", map[string]string{"user.agent-vm.managed": "native-v1", "user.agent-vm.task": "task", "user.agent-vm.session": "session", "user.agent-vm.generation": "1"}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{
		"--project", "agents", "init", "images:debian/13", "container-check",
		"--profile", "agent-vm", "--network", "agentsbr0", "--storage", "agents",
		"--config", "boot.autostart=false",
		"--config", "user.agent-vm.generation=1", "--config", "user.agent-vm.managed=native-v1",
		"--config", "user.agent-vm.session=session", "--config", "user.agent-vm.task=task",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
	for _, arg := range got {
		if arg == "--vm" {
			t.Fatal("container initialization must not request an Incus VM")
		}
	}
}

func TestIncusQueryUsesProjectQueryParameter(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\nprintf '%s\\n' '{\"config\":{\"user.agent-vm.managed\":\"native-v1\"}}'\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)

	client := NewIncusClient(NewRunner(), "agents")
	value, err := client.Config(context.Background(), "instance-check")
	if err != nil {
		t.Fatal(err)
	}
	if value["config"].(map[string]any)["user.agent-vm.managed"] != "native-v1" {
		t.Fatalf("query response = %#v", value)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"query", "/1.0/instances/instance-check?project=agents"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
}
func TestIncusImageQueryUsesProjectAndParsesIdentity(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	fingerprint := strings.Repeat("d", 64)
	script := `#!/bin/sh
printf '%s\n' "$@" > "$INCUS_ARGV_LOG"
printf '{"fingerprint":"%s","architecture":"x86_64","type":"container","properties":{"os":"debian"}}\n' "$INCUS_IMAGE_FINGERPRINT"
`
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)
	t.Setenv("INCUS_IMAGE_FINGERPRINT", fingerprint)

	client := NewIncusClient(NewRunner(), "agents")
	info, err := client.QueryImage(context.Background(), fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if info.Fingerprint != fingerprint || info.Architecture != "x86_64" || info.InstanceType != "container" || info.Properties["os"] != "debian" {
		t.Fatalf("image info = %#v", info)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"query", "/1.0/images/" + fingerprint + "?project=agents"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
}

func TestIncusRemoteImageSizeUsesConfiguredSourceAndFingerprint(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	fingerprint := strings.Repeat("e", 64)
	script := `#!/bin/sh
printf '%s\n' "$@" > "$INCUS_ARGV_LOG"
printf '{"fingerprint":"%s","architecture":"x86_64","type":"container","size":4096}\n' "$INCUS_IMAGE_FINGERPRINT"
`
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)
	t.Setenv("INCUS_IMAGE_FINGERPRINT", fingerprint)

	client := NewIncusClient(NewRunner(), "agents")
	size, err := client.QueryRemoteImageSize(context.Background(), "approved", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if size != 4096 {
		t.Fatalf("remote image size = %d, want 4096", size)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"--project", "agents", "image", "info", "approved:" + fingerprint, "--format", "json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
}

func TestIncusStoragePoolAvailableBytesUsesPoolResources(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\nprintf '%s\\n' '{\"space\":{\"space_available\":8192}}'\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)
	client := NewIncusClient(NewRunner(), "agents", ClientOptions{Pool: "managed-pool"})
	available, err := client.StoragePoolAvailableBytes(context.Background())
	if err != nil || available != 8192 {
		t.Fatalf("available=%d err=%v", available, err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"query", "/1.0/storage-pools/managed-pool/resources?project=agents"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
}

func TestIncusStoragePoolCapacityVerifiesDirectoryPoolSource(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$INCUS_ARGV_LOG"
printf '%s\n' '{"name":"agents","driver":"dir","config":{"source":"'"$INCUS_STORAGE_PATH"'"}}'
`
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	storagePath := t.TempDir()
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)
	t.Setenv("INCUS_STORAGE_PATH", storagePath)

	client := NewIncusClient(NewRunner(), "agents", ClientOptions{Pool: "agents", StoragePath: storagePath})
	capacity, err := client.StoragePoolCapacity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if capacity.TotalBytes <= 0 || capacity.FreeBytes <= 0 || capacity.FreeBytes > capacity.TotalBytes {
		t.Fatalf("capacity = %#v", capacity)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"query", "/1.0/storage-pools/agents?project=default"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
}

func TestIncusStoragePoolCapacityFailsClosedOnUnverifiedPool(t *testing.T) {
	cases := []struct {
		name        string
		storagePath string
		response    string
	}{
		{name: "missing source path", storagePath: "", response: `{"name":"agents","driver":"dir","config":{"source":""}}`},
		{name: "wrong pool name", storagePath: "/configured", response: `{"name":"other","driver":"dir","config":{"source":"/configured"}}`},
		{name: "wrong driver", storagePath: "/configured", response: `{"name":"agents","driver":"zfs","config":{"source":"/configured"}}`},
		{name: "wrong source", storagePath: "/configured", response: `{"name":"agents","driver":"dir","config":{"source":"/other"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '%s'\n", tc.response)
			if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			client := NewIncusClient(NewRunner(), "agents", ClientOptions{Pool: "agents", StoragePath: tc.storagePath})
			if _, err := client.StoragePoolCapacity(context.Background()); err == nil {
				t.Fatal("unverified storage pool was accepted")
			}
		})
	}
}

func TestStorageCapacityRejectsInvalidBlockCountsAndMultiplicationOverflow(t *testing.T) {
	if _, err := storageCapacityFromBlocks(^uint64(0), 1, 2); err == nil {
		t.Fatal("overflowing total capacity was accepted")
	}
	if _, err := storageCapacityFromBlocks(2, ^uint64(0), 2); err == nil {
		t.Fatal("free block count greater than total was accepted")
	}
}

func TestIncusVerificationInitCopiesOnlyRuntimeSettingsWithoutProductionDevices(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := "#!/bin/sh\nif [ \"$1\" = query ]; then printf '%s\\n' '{\"config\":{\"security.privileged\":\"false\",\"security.nesting\":\"true\",\"security.idmap.base\":\"65536\",\"security.idmap.size\":\"65536\",\"raw.lxc\":\"must-not-copy\"},\"devices\":{\"secret\":{\"type\":\"disk\"}}}'; exit 0; fi\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)

	client := NewIncusClient(NewRunner(), "agents", ClientOptions{Profile: "production", Network: "agentsbr0", Pool: "agents"})
	fingerprint := strings.Repeat("a", 64)
	if err := client.InitVerification(context.Background(), fingerprint, "image-check"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"--project", "agents", "init", fingerprint, "image-check", "--no-profiles", "--ephemeral", "--storage", "agents", "--config", "boot.autostart=false", "--config", "user.agent-vm.image-check=" + fingerprint, "--config", "security.privileged=false", "--config", "security.nesting=true", "--config", "security.idmap.base=65536", "--config", "security.idmap.size=65536"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
}

func TestIncusVerificationInitRejectsANonFingerprintImage(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\nprintf '%s\\n' '{\"config\":{}}'\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)

	client := NewIncusClient(NewRunner(), "agents", ClientOptions{Pool: "agents"})
	err := client.InitVerification(context.Background(), "image-fingerprint", "image-check")
	if err == nil || !strings.Contains(err.Error(), "invalid verification image fingerprint") {
		t.Fatalf("non-fingerprint image error = %v", err)
	}
	if _, statErr := os.Stat(logPath); !os.IsNotExist(statErr) {
		t.Fatalf("non-fingerprint image reached Incus: %v", statErr)
	}
}

func TestIncusImageCopyUsesRemoteSourceAndLocalTarget(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)

	fingerprint := strings.Repeat("a", 64)
	client := NewIncusClient(NewRunner(), "agents")
	if err := client.CopyImage(context.Background(), "approved", fingerprint); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"--project", "agents", "image", "copy", "approved:" + fingerprint, "local:"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
}

func TestIncusImageImportUsesPrivateStagingAndParsesFingerprint(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	fingerprint := strings.Repeat("b", 64)
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\nprintf 'Image imported with fingerprint: %s\\n' \"$INCUS_IMAGE_FINGERPRINT\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)
	t.Setenv("INCUS_IMAGE_FINGERPRINT", fingerprint)

	stagingPath := filepath.Join(t.TempDir(), "staging")
	if err := os.Mkdir(stagingPath, 0o700); err != nil {
		t.Fatal(err)
	}
	client := NewIncusClient(NewRunner(), "agents")
	gotFingerprint, err := client.ImportImage(context.Background(), stagingPath, "unified", []byte("metadata"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotFingerprint != fingerprint {
		t.Fatalf("fingerprint = %q, want %q", gotFingerprint, fingerprint)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(got) != 6 || !reflect.DeepEqual(got[:4], []string{"--project", "agents", "image", "import"}) || got[5] != "local:" {
		t.Fatalf("incus argv = %#v", got)
	}
	stagedPath := got[4]
	relative, err := filepath.Rel(stagingPath, stagedPath)
	if err != nil || relative == "." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.Base(stagedPath) != "image" {
		t.Fatalf("staged path = %q, relative = %q", stagedPath, relative)
	}
	entries, err := os.ReadDir(stagingPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging entries remain after import: %#v", entries)
	}
}

func TestIncusImageDeleteTreatsMissingImageAsIdempotent(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\nprintf '%s\\n' 'Error: Image not found' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)

	fingerprint := strings.Repeat("c", 64)
	client := NewIncusClient(NewRunner(), "agents")
	if err := client.DeleteImage(context.Background(), fingerprint); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"--project", "agents", "image", "delete", "local:" + fingerprint}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incus argv = %#v, want %#v", got, want)
	}
}

func TestImageVerificationScriptReportsMissingToolsAsUnsuitable(t *testing.T) {
	command := exec.Command("sh", "-c", verificationScript, "agent-vm-image-check", "bun", "tool-that-is-not-installed")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("verification script error = %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	want := []string{"runtime=true", "sync_tool=false", "guest_ready=false"}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("verification output = %#v, want %#v", lines, want)
	}
}

func TestIsNotFoundRejectsUnrelatedOrUncertainFailures(t *testing.T) {
	exitErr := exec.Command("false").Run()
	for _, diagnostic := range []string{"project not found", "server returned 404", "transport error: route does not exist"} {
		err := &CommandError{Result: Result{Code: 1, Stderr: []byte(diagnostic)}, Cause: exitErr}
		if IsNotFound(err, "missing", "agents") {
			t.Errorf("unrelated failure %q classified as missing instance", diagnostic)
		}
	}
	err := &CommandError{Result: Result{Stderr: []byte("instance not found")}, Cause: context.DeadlineExceeded}
	if IsNotFound(err, "missing", "agents") {
		t.Fatal("timed-out query classified as missing instance")
	}
	for _, result := range []Result{
		{Code: 1, Stderr: []byte("instance not found"), StdoutTruncated: true},
		{Code: 1, Stderr: []byte("instance not found"), StderrTruncated: true},
	} {
		if IsNotFound(&CommandError{Result: result, Cause: exitErr}, "missing", "agents") {
			t.Fatal("truncated diagnostic classified as missing instance")
		}
	}
}

func TestIncusConfigRejectsGenericMissingInstance(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte("#!/bin/sh\necho 'Error: Instance not found' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := NewIncusClient(NewRunner(), "agents").Config(context.Background(), "missing")
	if IsNotFound(err, "missing", "agents") {
		t.Fatalf("generic config error = %v, classified as confirmed instance missing", err)
	}
}

func TestIncusConfigRecognizesContextualMissingInstance(t *testing.T) {
	for _, label := range []string{"project", "projectName"} {
		t.Run(label, func(t *testing.T) {
			binDir := t.TempDir()
			diagnostic := `Error: Failed to fetch instance "missing" in ` + label + ` "agents": Instance not found`
			script := "#!/bin/sh\necho '" + diagnostic + "' >&2\nexit 1\n"
			if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			_, err := NewIncusClient(NewRunner(), "agents").Config(context.Background(), "missing")
			if !IsNotFound(err, "missing", "agents") {
				t.Fatalf("contextual not-found not recognized: %v", err)
			}
			if IsNotFound(err, "other", "agents") || IsNotFound(err, "missing", "other") {
				t.Fatal("unrelated instance or project classified as absent")
			}
			for _, truncated := range []Result{{Code: 1, Stderr: []byte(diagnostic), StderrTruncated: true}, {Code: 1, Stderr: []byte("Error: Instance not found")}} {
				if IsNotFound(&CommandError{Result: truncated, Cause: exec.Command("false").Run()}, "missing", "agents") {
					t.Fatal("uncertain diagnostic classified as absent")
				}
			}
		})
	}
}

func TestIncusMetricsUsesBoundedProjectQuery(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\nprintf '%s\\n' 'incus_cpu_seconds_total{project=\"agents\"} 1'\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)
	text, err := NewIncusClient(NewRunner(), "agents & restricted").PrometheusMetrics(context.Background())
	if err != nil || !strings.Contains(text, "incus_cpu_seconds_total") {
		t.Fatalf("metrics: %q %v", text, err)
	}
	args, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(args) != "query\n/1.0/metrics?project=agents+%26+restricted\n" {
		t.Fatalf("unexpected metrics command: %s", args)
	}
}

func TestIncusVerificationRuntimeProfileFailureDoesNotCreateContainer(t *testing.T) {
	for _, output := range []string{"not-json", `{}`, `{"config":{"security.privileged":true}}`} {
		t.Run(output, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "mutation")
			script := "#!/bin/sh\nif [ \"$1\" = query ]; then printf '%s\\n' \"$PROFILE_RESPONSE\"; exit 0; fi\nprintf mutation > \"$MUTATION_LOG\"\n"
			if err := os.WriteFile(filepath.Join(dir, "incus"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("PROFILE_RESPONSE", output)
			t.Setenv("MUTATION_LOG", log)
			client := NewIncusClient(NewRunner(), "agents", ClientOptions{Profile: "runtime", Pool: "pool"})
			if err := client.InitVerification(context.Background(), strings.Repeat("c", 64), "check"); err == nil {
				t.Fatal("invalid runtime profile must fail")
			}
			if _, err := os.Stat(log); !os.IsNotExist(err) {
				t.Fatalf("invalid profile caused native mutation: %v", err)
			}
		})
	}
}

func TestScanVerificationInstancesSeparatesOwnedFromUnattributed(t *testing.T) {
	binDir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' '[
  {"name":"instance-session","status":"Running","created_at":"2026-11-20T00:00:00Z","config":{"user.agent-vm.managed":"native-v1"}},
  {"name":"agent-vm-image-check-aaaaaaaaaaaa","status":"Running","created_at":"2026-11-20T00:00:00Z","config":{"user.agent-vm.image-check":"` + strings.Repeat("a", 64) + `"}},
  {"name":"agent-vm-image-check-bbbbbbbbbbbb","status":"Stopped","created_at":"2026-11-21T00:00:00Z","config":{"user.agent-vm.image-check":"` + strings.Repeat("b", 64) + `"}}
]'
`
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	client := NewIncusClient(NewRunner(), "agents")
	scan, err := client.ScanVerificationInstances(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Unattributed) != 0 {
		t.Fatalf("unexpected unattributed instances: %#v", scan.Unattributed)
	}
	if len(scan.Candidates) != 2 {
		t.Fatalf("candidates = %#v", scan.Candidates)
	}
	if scan.Candidates[0].Name != "agent-vm-image-check-aaaaaaaaaaaa" || scan.Candidates[0].Fingerprint != strings.Repeat("a", 64) || scan.Candidates[0].CreatedAt.IsZero() {
		t.Fatalf("first candidate = %#v", scan.Candidates[0])
	}
	if scan.Candidates[1].Status != "Stopped" {
		t.Fatalf("second candidate = %#v", scan.Candidates[1])
	}
}

func TestScanVerificationInstancesNeverTrustsTheNameAlone(t *testing.T) {
	binDir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' '[
  {"name":"agent-vm-image-check-cccccccccccc","status":"Stopped","created_at":"2026-11-20T00:00:00Z","config":{}},
  {"name":"instance-session","status":"Stopped","created_at":"2026-11-20T00:00:00Z","config":{"user.agent-vm.image-check":"` + strings.Repeat("d", 64) + `"}},
  {"name":"agent-vm-image-check-dddddddddddd","status":"Stopped","created_at":"2026-11-20T00:00:00Z","config":{"user.agent-vm.image-check":"not-a-fingerprint"}}
]'
`
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	scan, err := NewIncusClient(NewRunner(), "agents").ScanVerificationInstances(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Candidates) != 0 {
		t.Fatalf("unproven instances were offered for deletion: %#v", scan.Candidates)
	}
	want := []string{"agent-vm-image-check-cccccccccccc", "agent-vm-image-check-dddddddddddd", "instance-session"}
	if !reflect.DeepEqual(scan.Unattributed, want) {
		t.Fatalf("unattributed = %#v, want %#v", scan.Unattributed, want)
	}
}

func TestScanVerificationInstancesRejectsAPartialInventory(t *testing.T) {
	for _, name := range []string{"malformed entry", "missing config", "malformed name"} {
		t.Run(name, func(t *testing.T) {
			body := map[string]string{
				"malformed entry": `[{"name":"instance-session","status":"Running","created_at":"2026-11-20T00:00:00Z","config":{}}, "unexpected"]`,
				"missing config":  `[{"name":"agent-vm-image-check-aaaaaaaaaaaa","status":"Running","created_at":"2026-11-20T00:00:00Z"}]`,
				"malformed name":  `[{"name":7,"status":"Running","created_at":"2026-11-20T00:00:00Z","config":{}}]`,
			}[name]
			scan, err := scanVerificationBody(t, body)
			if err == nil {
				t.Fatalf("a broken inventory was accepted: %#v", scan)
			}
			if len(scan.Candidates) != 0 || len(scan.Unattributed) != 0 {
				t.Fatalf("a failed scan still returned instances: %#v", scan)
			}
		})
	}
}

// An unreadable instance age is the one defect a whole-round error would hide:
// the instance would vanish from both lists and never be reclaimed or reported.
func TestScanVerificationInstancesDegradesAnUnreadableCreatedAt(t *testing.T) {
	body := `[{"name":"agent-vm-image-check-aaaaaaaaaaaa","status":"Running","config":{"user.agent-vm.image-check":"` + strings.Repeat("a", 64) + `"}}]`
	scan, err := scanVerificationBody(t, body)
	if err != nil {
		t.Fatalf("an unreadable created_at must degrade, not fail the round: %v", err)
	}
	if len(scan.Candidates) != 0 {
		t.Fatalf("an instance without a usable age became a deletion candidate: %#v", scan.Candidates)
	}
	want := []string{"agent-vm-image-check-aaaaaaaaaaaa"}
	if !reflect.DeepEqual(scan.Unattributed, want) {
		t.Fatalf("unattributed = %#v, want %#v", scan.Unattributed, want)
	}
}

func TestScanVerificationInstancesQueriesTheConfiguredProject(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "incus-argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$INCUS_ARGV_LOG\"\nprintf '%s\\n' '[]'\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INCUS_ARGV_LOG", logPath)

	if _, err := NewIncusClient(NewRunner(), "agents").ScanVerificationInstances(context.Background()); err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(argv)), "\n")
	want := []string{"query", "/1.0/instances?project=agents&recursion=2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("instance inventory query = %#v, want %#v", got, want)
	}
}

func scanVerificationBody(t *testing.T, body string) (VerificationScan, error) {
	t.Helper()
	binDir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' '" + body + "'\n"
	if err := os.WriteFile(filepath.Join(binDir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return NewIncusClient(NewRunner(), "agents").ScanVerificationInstances(context.Background())
}

func TestIsInstanceGoneAcceptsIncusDeleteDiagnosticsOnly(t *testing.T) {
	exitErr := exec.Command("false").Run()
	name := "agent-vm-image-check-abcdef123456"
	diagnostic := `Error: Failed checking instance exists "local:` + name + `": Failed to fetch instance "` + name + `" in project "agents": Instance not found`
	deleteErr := &CommandError{Result: Result{Code: 1, Stderr: []byte(diagnostic)}, Cause: exitErr}
	if !IsInstanceGone(deleteErr, name) {
		t.Fatal("incus delete of a missing instance was not recognized")
	}
	if IsInstanceGone(deleteErr, "agent-vm-image-check-other") {
		t.Fatal("a diagnostic for another instance was accepted")
	}
	if IsNotFound(deleteErr, name, "agents") {
		t.Fatal("strict destroy finalization must not accept the wrapped delete diagnostic")
	}
	for _, unrelated := range []string{"project not found", "server returned 404", "transport error: route does not exist", "instance not found"} {
		if IsInstanceGone(&CommandError{Result: Result{Code: 1, Stderr: []byte(unrelated)}, Cause: exitErr}, name) {
			t.Fatalf("unrelated diagnostic was accepted: %q", unrelated)
		}
	}
	truncated := &CommandError{Result: Result{Code: 1, Stderr: []byte(diagnostic), StderrTruncated: true}, Cause: exitErr}
	if IsInstanceGone(truncated, name) {
		t.Fatal("truncated output was trusted")
	}
}
