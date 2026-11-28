package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStateBackendDoesNotExposeDSN(t *testing.T) {
	for _, test := range []struct {
		name  string
		value string
		want  string
	}{
		{name: "sqlite", value: "/var/lib/agent-vm-native/state.sqlite3", want: "sqlite"},
		{name: "rqlite with credentials", value: "https://user:secret@example.invalid/db?x=1", want: "rqlite"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := stateBackend(test.value); got != test.want {
				t.Fatalf("stateBackend(%q) = %q, want %q", test.value, got, test.want)
			}
		})
	}
}

// Startup must provision the staging directory the account override points at,
// because nothing else creates it on a live host. The probe has to report
// capacity for that directory once it exists.
func TestEnsureUploadStagingDirectoryCreatesPrivateDirectory(t *testing.T) {
	target := filepath.Join(t.TempDir(), "image-staging")
	// A configured path can be provisioned later, so capacity must stay
	// reportable through the nearest existing ancestor instead of failing.
	if bytes, err := availableStagingBytes(target); err != nil || bytes <= 0 {
		t.Fatalf("missing staging directory could not report capacity: %d, %v", bytes, err)
	}
	if err := ensureUploadStagingDirectory(target); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("staging directory mode = %v, want dir 0700", info.Mode())
	}
	if bytes, err := availableStagingBytes(target); err != nil || bytes <= 0 {
		t.Fatalf("staging capacity after provisioning = %d, %v", bytes, err)
	}
}

// A staging directory owned by another user must not be adopted or measured:
// the upload path requires the service account to own it.
func TestEnsureUploadStagingDirectoryRejectsForeignOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to create a foreign-owned directory")
	}
	target := filepath.Join(t.TempDir(), "foreign-staging")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(target, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if err := ensureUploadStagingDirectory(target); err == nil {
		t.Fatal("adopted a staging directory owned by another user")
	}
	if _, err := availableStagingBytes(target); err == nil {
		t.Fatal("measured a staging directory owned by another user")
	}
}
