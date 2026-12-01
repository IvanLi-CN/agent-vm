package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validConfig() Config {
	value := Defaults()
	value.StateDB = "/var/lib/agent-vm-native/state.sqlite3"
	value.ImageFingerprint = strings.Repeat("a", 64)
	value.ImageAlias = "agent-image"
	value.Project = "agents"
	value.Profile = "default"
	value.Network = "agent-net"
	value.NetworkACL = "agent-vm-acl"
	value.Pool = "default"
	value.HostAddress = "192.0.2.1"
	value.StoragePath = "/var/lib/agent-vm-native"
	value.VMIPStart = "192.0.2.10"
	value.VMIPEnd = "192.0.2.200"
	value.GatewayIP = "192.0.2.1"
	value.PortStart = 22000
	value.PortEnd = 22999
	return value
}

func TestValidateRequiresDeploymentIdentity(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	missing := validConfig()
	missing.HostAddress = ""
	if err := missing.Validate(); err == nil || !strings.Contains(err.Error(), "config_missing") {
		t.Fatalf("missing host address error = %v", err)
	}
	invalid := validConfig()
	invalid.ImageFingerprint = strings.Repeat("A", 64)
	if err := invalid.Validate(); err == nil || !strings.Contains(err.Error(), "config_invalid") {
		t.Fatalf("invalid image fingerprint error = %v", err)
	}
}

func TestValidateAcceptsLegacyRenewalDefault(t *testing.T) {
	value := validConfig()
	value.RenewSeconds = 900
	value.MaxLeaseSeconds = 7200
	if err := value.Validate(); err != nil {
		t.Fatalf("legacy renewal config = %v", err)
	}
	value.RenewSeconds = 899
	if err := value.Validate(); err == nil || !strings.Contains(err.Error(), "renew_seconds") {
		t.Fatalf("below-legacy renewal config = %v", err)
	}
}

func TestDefaultsUseSafeDiskWatermarks(t *testing.T) {
	value := Defaults()
	if value.DiskLowBytes != 10*1024*1024*1024 || value.DiskTargetBytes != 20*1024*1024*1024 {
		t.Fatalf("disk watermark defaults = low:%d target:%d", value.DiskLowBytes, value.DiskTargetBytes)
	}
}

func TestSlotDefaultsUseIsolatedMetricsDirectory(t *testing.T) {
	value := Defaults()
	if value.Slot != "blue" || value.MetricsDir != "/run/agent-vm-native/blue/metrics" {
		t.Fatalf("defaults slot=%q metrics=%q", value.Slot, value.MetricsDir)
	}
	value = validConfig()
	value.Slot = "green"
	value.MetricsDir = ""
	if err := value.Validate(); err != nil {
		t.Fatal(err)
	}
	if value.MetricsDir != "" {
		t.Fatalf("explicit empty metrics directory was changed during validation: %q", value.MetricsDir)
	}
}

func TestLoadRejectsMissingRawEnvironmentFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"state_db":"/tmp/state.sqlite3"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "config_missing") {
		t.Fatalf("missing config error = %v", err)
	}
}

func TestLogicalLimitUsesExactDecimalRatio(t *testing.T) {
	limit, err := LogicalLimit(15, json.Number("1.1"))
	if err != nil {
		t.Fatal(err)
	}
	if limit != 16 {
		t.Fatalf("logical limit = %d, want 16", limit)
	}
	if _, err := LogicalLimit(15, json.Number("0.9")); err == nil {
		t.Fatal("ratio below one was accepted")
	}
	if limit, err := LogicalLimit(15, json.Number("1e1")); err != nil || limit != 150 {
		t.Fatalf("exponent ratio = %d, %v", limit, err)
	}
}

func TestCanonicalAdmissionFieldsValidate(t *testing.T) {
	value := validConfig()
	value.CPUOvercommitRatio = json.Number("4")
	value.MemoryOvercommitRatio = json.Number("2")
	value.CPUStartupPressureFullAvg10Percent = 50
	if err := value.Validate(); err != nil {
		t.Fatal(err)
	}
	value.CPUOvercommitRatio = json.Number("0.9")
	if err := value.Validate(); err == nil || !strings.Contains(err.Error(), "cpu_overcommit_ratio") {
		t.Fatalf("invalid CPU ratio error = %v", err)
	}
}

func TestLoadPreservesCanonicalAdmissionFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	value := validConfig()
	value.CPUOvercommitRatio = json.Number("1.1")
	value.MemoryOvercommitRatio = json.Number("2")
	value.CPUStartupPressureFullAvg10Percent = 50
	value.CreateCostBytes = 7 * 1024 * 1024 * 1024
	value.ResumeCostBytes = 2 * 1024 * 1024 * 1024
	value.ResizeCostBytes = 3 * 1024 * 1024 * 1024
	value.DiskLowBytes = 11 * 1024 * 1024 * 1024
	value.DiskTargetBytes = 22 * 1024 * 1024 * 1024
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CPUOvercommitRatio.String() != "1.1" || loaded.MemoryOvercommitRatio.String() != "2" || loaded.CPUStartupPressureFullAvg10Percent != 50 ||
		loaded.CreateCostBytes != value.CreateCostBytes || loaded.ResumeCostBytes != value.ResumeCostBytes || loaded.ResizeCostBytes != value.ResizeCostBytes ||
		loaded.DiskLowBytes != value.DiskLowBytes || loaded.DiskTargetBytes != value.DiskTargetBytes {
		t.Fatalf("loaded admission policy = %#v", loaded)
	}
}

func TestLoadDerivesSlotScopedPathsWhenOmitted(t *testing.T) {
	value := validConfig()
	value.Slot = "green"
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	delete(raw, "socket")
	delete(raw, "metrics_dir")
	data, err = json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Socket != "/run/agent-vm-native/green/control.sock" || loaded.MetricsDir != "/run/agent-vm-native/green/metrics" {
		t.Fatalf("derived slot paths = socket:%q metrics:%q", loaded.Socket, loaded.MetricsDir)
	}
}

func TestManagementSessionLifetimesAreBounded(t *testing.T) {
	base := func() ManagementConfig {
		return ManagementConfig{
			Enabled: true, ExternalOrigin: "https://console.example",
			OIDC:              OIDCConfig{Issuer: "https://issuer.example", ClientID: "client", ClientSecret: "secret", RedirectURI: "https://console.example/api/v1/auth/oidc/callback"},
			AdminPrincipal:    AdminPrincipalConfig{Issuer: "https://issuer.example", Subject: "admin", Capabilities: []string{"read"}},
			SessionTTLSeconds: 900,
		}
	}
	touch := func(value int64) *int64 { return &value }

	config := base()
	config.SessionIdleTTLSeconds = 30 * 24 * 60 * 60
	config.SessionAbsoluteTTLSeconds = 90 * 24 * 60 * 60
	config.SessionTouchIntervalSeconds = touch(900)
	if err := config.Validate(true); err != nil {
		t.Fatalf("valid sliding config rejected: %v", err)
	}
	if window, sliding := config.SessionTouchWindow(); !sliding || window != 900*time.Second {
		t.Fatalf("touch window = %s sliding=%v", window, sliding)
	}

	for name, mutate := range map[string]func(*ManagementConfig){
		"idle without absolute": func(c *ManagementConfig) { c.SessionIdleTTLSeconds = 3600 },
		"absolute below idle":   func(c *ManagementConfig) { c.SessionIdleTTLSeconds = 3600; c.SessionAbsoluteTTLSeconds = 1800 },
		"idle above limit": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 367 * 24 * 60 * 60
			c.SessionAbsoluteTTLSeconds = 400 * 24 * 60 * 60
		},
		"absolute above limit": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 3600
			c.SessionAbsoluteTTLSeconds = 731 * 24 * 60 * 60
		},
		"touch above half idle": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 3600
			c.SessionAbsoluteTTLSeconds = 7200
			c.SessionTouchIntervalSeconds = touch(1801)
		},
		"negative touch": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 3600
			c.SessionAbsoluteTTLSeconds = 7200
			c.SessionTouchIntervalSeconds = touch(-1)
		},
		"absolute without idle": func(c *ManagementConfig) { c.SessionAbsoluteTTLSeconds = 7200 },
		"touch without idle":    func(c *ManagementConfig) { c.SessionTouchIntervalSeconds = touch(60) },
		"idle below minimum": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 59
			c.SessionAbsoluteTTLSeconds = 59
			c.SessionTouchIntervalSeconds = touch(29)
		},
		"default touch above half idle": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 900
			c.SessionAbsoluteTTLSeconds = 7200
		},
	} {
		candidate := base()
		mutate(&candidate)
		if err := candidate.Validate(true); err == nil {
			t.Errorf("%s: invalid lifetime accepted", name)
		}
	}

	// The inclusive boundaries must be accepted.
	for name, mutate := range map[string]func(*ManagementConfig){
		"idle at minimum": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 60
			c.SessionAbsoluteTTLSeconds = 60
			c.SessionTouchIntervalSeconds = touch(30)
		},
		"absolute equal to idle": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 3600
			c.SessionAbsoluteTTLSeconds = 3600
		},
		"all at maximum": func(c *ManagementConfig) {
			c.SessionIdleTTLSeconds = 366 * 24 * 60 * 60
			c.SessionAbsoluteTTLSeconds = 730 * 24 * 60 * 60
			c.SessionTouchIntervalSeconds = touch(183 * 24 * 60 * 60)
		},
	} {
		candidate := base()
		mutate(&candidate)
		if err := candidate.Validate(true); err != nil {
			t.Errorf("%s: inclusive boundary rejected: %v", name, err)
		}
	}

	// An absent touch key falls back to the documented default, which must
	// itself satisfy the half-idle rule.
	defaulted := base()
	defaulted.SessionIdleTTLSeconds = 3600
	defaulted.SessionAbsoluteTTLSeconds = 7200
	if err := defaulted.Validate(true); err != nil {
		t.Fatalf("default touch window rejected: %v", err)
	}
	if window, sliding := defaulted.SessionTouchWindow(); !sliding || window != 900*time.Second {
		t.Fatalf("default touch window = %s sliding=%v", window, sliding)
	}

	// An explicit zero touch window means "touch on every request".
	always := base()
	always.SessionIdleTTLSeconds = 3600
	always.SessionAbsoluteTTLSeconds = 7200
	always.SessionTouchIntervalSeconds = touch(0)
	if err := always.Validate(true); err != nil {
		t.Fatalf("zero touch window rejected: %v", err)
	}
	if window, sliding := always.SessionTouchWindow(); !sliding || window != 0 {
		t.Fatalf("zero touch window = %s sliding=%v", window, sliding)
	}

	// The legacy fixed lifetime keeps working with no sliding fields.
	legacy := base()
	if err := legacy.Validate(true); err != nil {
		t.Fatalf("legacy fixed config rejected: %v", err)
	}
	if _, sliding := legacy.SessionTouchWindow(); sliding {
		t.Fatal("legacy config reported sliding sessions")
	}
}

func TestManagementConfigRequiresSeparateAuthenticatedBoundaries(t *testing.T) {
	value := validConfig()
	value.Management = ManagementConfig{
		Enabled: true, ExternalOrigin: "https://console.example",
		OIDC:                 OIDCConfig{Issuer: "https://issuer.example", ClientID: "client", ClientSecret: "secret", RedirectURI: "https://console.example/api/v1/auth/oidc/callback"},
		AdminPrincipal:       AdminPrincipalConfig{Issuer: "https://issuer.example", Subject: "admin", Capabilities: []string{"read"}},
		ForwardAuth:          ForwardAuthConfig{SocketPath: "/run/agent-vm-native/proxy.sock", PeerUID: 1001, IdentityHeader: "X-Forwarded-User"},
		AllowedAdminSubjects: []string{"admin@example"}, WebUID: 1002,
		SessionTTLSeconds: 900,
		Authority:         ManagementAuthorityConfig{SocketPath: "/run/agent-vm-native/authority.sock", ExpectedWebUID: 1002},
	}
	if err := value.Validate(); err != nil {
		t.Fatal(err)
	}
	value.Management.Authority.SocketPath = value.Socket
	if err := value.Validate(); err == nil || !strings.Contains(err.Error(), "distinct from the control socket") {
		t.Fatalf("shared control socket error = %v", err)
	}
	value = validConfig()
	value.Management = ManagementConfig{
		Enabled: true, ExternalOrigin: "https://console.example", ForwardAuth: ForwardAuthConfig{SocketPath: "/run/proxy.sock", PeerUID: 1001, IdentityHeader: "X-Forwarded-User"},
		OIDC:                 OIDCConfig{Issuer: "https://issuer.example", ClientID: "client", ClientSecret: "secret", RedirectURI: "https://console.example/api/v1/auth/oidc/callback"},
		AdminPrincipal:       AdminPrincipalConfig{Issuer: "https://issuer.example", Subject: "admin", Capabilities: []string{"read"}},
		AllowedAdminSubjects: []string{"admin@example"}, WebUID: 1002, Authority: ManagementAuthorityConfig{SocketPath: "/run/authority.sock", ExpectedWebUID: 1002},
		Upload: ManagementUploadConfig{Enabled: true, MaxBytes: 1024, StagingPath: "/", MinimumFreeBytes: 512},
	}
	if err := value.Validate(); err == nil || !strings.Contains(err.Error(), "private directory") {
		t.Fatalf("root staging error = %v", err)
	}
}

func TestManagementConfigRejectsUnsafeIncusRemoteNames(t *testing.T) {
	value := validConfig()
	value.Management = ManagementConfig{
		Enabled: true, ExternalOrigin: "https://console.example",
		OIDC:                 OIDCConfig{Issuer: "https://issuer.example", ClientID: "client", ClientSecret: "secret", RedirectURI: "https://console.example/api/v1/auth/oidc/callback"},
		AdminPrincipal:       AdminPrincipalConfig{Issuer: "https://issuer.example", Subject: "admin", Capabilities: []string{"read"}},
		ForwardAuth:          ForwardAuthConfig{SocketPath: "/run/proxy.sock", PeerUID: 1001, IdentityHeader: "X-Forwarded-User"},
		AllowedAdminSubjects: []string{"admin@example"}, WebUID: 1002,
		TrustedImageSourceIDs: []string{"approved/remote"},
		Authority:             ManagementAuthorityConfig{SocketPath: "/run/authority.sock", ExpectedWebUID: 1002},
	}
	if err := value.Validate(); err == nil || !strings.Contains(err.Error(), "invalid Incus remote name") {
		t.Fatalf("unsafe remote error = %v", err)
	}
}

func TestManagementConfigRequiresPoolReserveForTrustedImages(t *testing.T) {
	value := validConfig()
	value.Management = ManagementConfig{
		Enabled: true, ExternalOrigin: "https://console.example",
		OIDC:                 OIDCConfig{Issuer: "https://issuer.example", ClientID: "client", ClientSecret: "secret", RedirectURI: "https://console.example/api/v1/auth/oidc/callback"},
		AdminPrincipal:       AdminPrincipalConfig{Issuer: "https://issuer.example", Subject: "admin", Capabilities: []string{"read"}},
		ForwardAuth:          ForwardAuthConfig{SocketPath: "/run/proxy.sock", PeerUID: 1001, IdentityHeader: "X-Forwarded-User"},
		AllowedAdminSubjects: []string{"admin@example"}, WebUID: 1002,
		TrustedImageSourceIDs: []string{"approved"},
		Authority:             ManagementAuthorityConfig{SocketPath: "/run/authority.sock", ExpectedWebUID: 1002},
	}
	if err := value.Validate(); err == nil || !strings.Contains(err.Error(), "minimum_free_bytes") {
		t.Fatalf("missing trusted image reserve error = %v", err)
	}
	value.Management.Upload.MinimumFreeBytes = 512
	if err := value.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestConfigRejectsUnsafeRequiredGuestTools(t *testing.T) {
	value := validConfig()
	value.RequiredGuestTools = []string{"bun;id"}
	if err := value.Validate(); err == nil || !strings.Contains(err.Error(), "required_guest_tools") {
		t.Fatalf("unsafe guest tool error = %v", err)
	}
}

func TestUnifiedWebExampleDoesNotRequireLegacyPeerBoundary(t *testing.T) {
	data, err := os.ReadFile("../../../../../deploy/assets/web.json.example")
	if err != nil {
		t.Fatal(err)
	}
	var example WebConfig
	if err := json.Unmarshal(data, &example); err != nil {
		t.Fatal(err)
	}
	cfg := validConfig()
	cfg.Management = example.Management
	cfg.Management.Enabled = true
	cfg.Management.ExternalOrigin = "https://deployment.example"
	cfg.Management.OIDC = OIDCConfig{Issuer: "https://identity.example", ClientID: "deployment", ClientSecret: "ephemeral-test-secret", RedirectURI: "https://deployment.example/api/v1/auth/oidc/callback"}
	cfg.Management.AdminPrincipal.Issuer = cfg.Management.OIDC.Issuer
	cfg.Management.AdminPrincipal.Subject = "deployment-administrator"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestStateHistoryRetentionDefaultsToThirtyDays(t *testing.T) {
	value := Defaults()
	want := int64(30 * 24 * 60 * 60)
	if value.StateHistoryRetentionSeconds != want {
		t.Fatalf("state history retention default = %d, want %d", value.StateHistoryRetentionSeconds, want)
	}
	for _, value := range []int64{0, -1, 59, 10*365*24*60*60 + 1} {
		invalid := validConfig()
		invalid.StateHistoryRetentionSeconds = value
		if err := invalid.Validate(); err == nil || !strings.Contains(err.Error(), "state_history_retention_seconds") {
			t.Fatalf("retention window %d error = %v", value, err)
		}
	}
	// A value that would overflow time.Duration once scaled to nanoseconds is
	// refused here rather than silently disabling the sweep downstream.
	overflowing := validConfig()
	overflowing.StateHistoryRetentionSeconds = 9223372037
	if err := overflowing.Validate(); err == nil || !strings.Contains(err.Error(), "state_history_retention_seconds") {
		t.Fatalf("overflowing retention window error = %v", err)
	}
}
