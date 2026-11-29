package webadmin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/config"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/management"
	"github.com/IvanLi-CN/agent-vm/skills/agent-vm-ops/control/internal/state"
)

// newSlidingConfig builds a management config with short sliding lifetimes so
// the tests advance a fake clock instead of sleeping.
func newSlidingConfig(t *testing.T) config.ManagementConfig {
	t.Helper()
	cfg := testManagementConfig(t)
	cfg.SessionTTLSeconds = 900
	cfg.SessionIdleTTLSeconds = 3600
	cfg.SessionAbsoluteTTLSeconds = 6 * 3600
	touch := int64(600)
	cfg.SessionTouchIntervalSeconds = &touch
	return cfg
}

type sessionHarness struct {
	server *UnifiedServer
	store  *state.Store
	cfg    config.ManagementConfig
	raw    string
	now    time.Time
}

func newSessionHarness(t *testing.T, base config.ManagementConfig) *sessionHarness {
	t.Helper()
	root := t.TempDir()
	store, err := state.OpenForTest(filepath.Join(root, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.SeedLegacyImage(context.Background(), strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	authority, err := NewAuthority(AuthorityOptions{Config: base, Management: management.New(store, management.Options{}), Store: store, ProductVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewUnifiedServer(UnifiedOptions{Config: base, Authority: authority, Store: store,
		Assets: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("index")}}})
	if err != nil {
		t.Fatal(err)
	}
	harness := &sessionHarness{server: server, store: store, cfg: base, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	server.Clock = func() time.Time { return harness.now }
	const raw = "harness-session-raw-value"
	harness.raw = raw
	lifetime := base.SessionTTLSeconds
	if base.SessionIdleTTLSeconds > 0 {
		lifetime = base.SessionIdleTTLSeconds
	}
	session := state.BrowserSession{
		SessionDigest:    digestString(raw),
		Issuer:           base.AdminPrincipal.Issuer,
		Subject:          base.AdminPrincipal.Subject,
		CSRFSecretDigest: digestString(server.OIDC.csrfToken(digestString(raw))),
		Capabilities:     base.AdminPrincipal.Capabilities,
		CreatedAt:        harness.now.Format(time.RFC3339Nano),
		ExpiresAt:        harness.now.Add(time.Duration(lifetime) * time.Second).Format(time.RFC3339Nano),
	}
	if err := store.InsertBrowserSession(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	return harness
}

func (h *sessionHarness) get(t *testing.T) (int, string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/session", nil)
	request.AddCookie(&http.Cookie{Name: managementSessionCookie, Value: h.raw})
	recorder := httptest.NewRecorder()
	h.server.Handler().ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.String()
}

func (h *sessionHarness) storedExpiry(t *testing.T) time.Time {
	t.Helper()
	session, err := h.store.GetBrowserSession(context.Background(), digestString(h.raw))
	if err != nil || session == nil {
		t.Fatalf("read session: %v", err)
	}
	parsed, err := time.Parse(time.RFC3339Nano, session.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// An actively used session must never fall out while the user keeps working.
func TestSlidingSessionSurvivesContinuousActivity(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	// The absolute lifetime is six hours; stay just inside it.
	for elapsed := time.Duration(0); elapsed < 5*time.Hour+50*time.Minute; elapsed += 10 * time.Minute {
		harness.now = harness.now.Add(10 * time.Minute)
		if code, body := harness.get(t); code != http.StatusOK {
			t.Fatalf("after %s of activity: %d %s", elapsed+10*time.Minute, code, body)
		}
	}
}

// Idle time equal to the configured idle lifetime must end the session.
func TestSlidingSessionExpiresAfterIdleLifetime(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	harness.now = harness.now.Add(3600*time.Second + time.Second)
	if code, _ := harness.get(t); code != http.StatusUnauthorized {
		t.Fatalf("idle session status = %d", code)
	}
}

// The absolute deadline is enforced even when the stored idle deadline still
// lies far in the future, which is what makes a lowered absolute lifetime apply
// to existing sessions.
func TestSlidingSessionRespectsAbsoluteDeadline(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	// Put the stored idle deadline far past the absolute cap so only the
	// recomputed absolute check can reject the request.
	if err := harness.store.TouchBrowserSession(context.Background(), digestString(harness.raw), harness.now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	harness.now = harness.now.Add(5 * time.Hour)
	if code, _ := harness.get(t); code != http.StatusOK {
		t.Fatalf("inside absolute deadline rejected: %d", code)
	}
	harness.now = harness.now.Add(2 * time.Hour)
	if stored := harness.storedExpiry(t); !stored.After(harness.now) {
		t.Fatalf("stored idle deadline expired first, so the absolute check was not exercised: %s", stored)
	}
	if code, _ := harness.get(t); code != http.StatusUnauthorized {
		t.Fatalf("past absolute deadline with a live idle deadline: %d", code)
	}
}

// A revoked session stops working immediately, without waiting for expiry.
func TestSlidingSessionRevokedIsRejected(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	if code, _ := harness.get(t); code != http.StatusOK {
		t.Fatal("live session rejected")
	}
	if err := harness.store.RevokeBrowserSession(context.Background(), digestString(harness.raw), harness.now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if code, _ := harness.get(t); code != http.StatusUnauthorized {
		t.Fatalf("revoked session status = %d", code)
	}
}

// Touch writes are throttled: continuous polling must not write on every
// request, but the deadline must still advance.
func TestSlidingSessionTouchIsThrottled(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	initial := harness.storedExpiry(t)
	// One poll every ten seconds for twenty minutes: 120 requests. With a
	// ten-minute throttle window the deadline may advance at most three times.
	writes := 0
	previous := initial
	for range 120 {
		harness.now = harness.now.Add(10 * time.Second)
		if code, _ := harness.get(t); code != http.StatusOK {
			t.Fatal("poll rejected")
		}
		if got := harness.storedExpiry(t); !got.Equal(previous) {
			writes++
			previous = got
		}
	}
	if writes == 0 {
		t.Fatal("deadline never advanced during twenty minutes of activity")
	}
	if writes > 3 {
		t.Fatalf("touch wrote %d times in twenty minutes; throttle window is 10m", writes)
	}
}

// Touch must advance only the management auth epoch so resource versions and
// pending previews stay valid.
func TestSlidingSessionTouchKeepsStateEpoch(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	beforeState, err := harness.store.StateEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	harness.now = harness.now.Add(50 * time.Minute)
	if code, _ := harness.get(t); code != http.StatusOK {
		t.Fatal("session rejected")
	}
	if got := harness.storedExpiry(t); !got.After(harness.now.Add(time.Hour)) {
		t.Fatalf("no touch occurred, so the epoch assertion proves nothing: %s", got)
	}
	afterState, err := harness.store.StateEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if beforeState != afterState {
		t.Fatalf("touch advanced state epoch: %s -> %s", beforeState, afterState)
	}
}

// A session written by one slot is visible and usable from the other slot, and
// the last writer wins when the two slots disagree about the idle lifetime.
func TestSlidingSessionIsSharedAcrossSlots(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	stricter := newSlidingConfig(t)
	stricter.SessionIdleTTLSeconds = 7200
	other, err := NewUnifiedServer(UnifiedOptions{Config: stricter, Authority: harness.server.Authority, Store: harness.store,
		Assets: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("index")}}})
	if err != nil {
		t.Fatal(err)
	}
	other.Clock = func() time.Time { return harness.now }

	harness.now = harness.now.Add(50 * time.Minute)
	if code, _ := harness.get(t); code != http.StatusOK {
		t.Fatal("first slot rejected the session")
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/session", nil)
	request.AddCookie(&http.Cookie{Name: managementSessionCookie, Value: harness.raw})
	recorder := httptest.NewRecorder()
	other.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("second slot rejected the session: %d", recorder.Code)
	}
	// The second slot's idle lifetime is longer, so its touch must write a
	// deadline only it would produce: now + 2h + the 10m window.
	want := harness.now.Add(2*time.Hour + 10*time.Minute)
	if got := harness.storedExpiry(t); !got.Equal(want) {
		t.Fatalf("second slot did not win the shared deadline: got %s want %s", got, want)
	}
}

// Without the idle lifetime configured, behaviour must match the previous
// fixed-lifetime contract exactly.
func TestFixedSessionTTLIsUnchanged(t *testing.T) {
	cfg := testManagementConfig(t)
	cfg.SessionTTLSeconds = 900
	harness := newSessionHarness(t, cfg)
	initial := harness.storedExpiry(t)
	// Stay inside the 900 second lifetime while confirming nothing slides.
	for range 20 {
		harness.now = harness.now.Add(30 * time.Second)
		if code, _ := harness.get(t); code != http.StatusOK {
			t.Fatal("fixed-lifetime session rejected early")
		}
	}
	if got := harness.storedExpiry(t); !got.Equal(initial) {
		t.Fatalf("fixed-lifetime session was touched: %s -> %s", initial, got)
	}
	harness.now = harness.now.Add(20 * time.Minute)
	if code, _ := harness.get(t); code != http.StatusUnauthorized {
		t.Fatalf("fixed-lifetime session outlived its TTL: %d", code)
	}
}

// The browser cookie is reissued on a touch with the remaining absolute
// lifetime; otherwise the browser would drop a session the server accepts.
func TestSlidingSessionReissuesCookieOnTouch(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	harness.now = harness.now.Add(50 * time.Minute)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/session", nil)
	request.AddCookie(&http.Cookie{Name: managementSessionCookie, Value: harness.raw})
	recorder := httptest.NewRecorder()
	harness.server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("session status = %d", recorder.Code)
	}
	var reissued *http.Cookie
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == managementSessionCookie && cookie.Value == harness.raw {
			reissued = cookie
		}
	}
	if reissued == nil {
		t.Fatalf("touch did not reissue the cookie: %#v", recorder.Result().Cookies())
	}
	// The absolute lifetime is six hours; at t=50m about 5h10m remain.
	wantMaxAge := int((5 * time.Hour).Seconds())
	if reissued.MaxAge < wantMaxAge || reissued.MaxAge > wantMaxAge+3600 {
		t.Fatalf("cookie MaxAge = %d, want about %d", reissued.MaxAge, wantMaxAge)
	}
	if !reissued.Secure || !reissued.HttpOnly || reissued.SameSite != http.SameSiteStrictMode || reissued.Path != "/" {
		t.Fatalf("reissued cookie lost security attributes: %#v", reissued)
	}
}

// assertClearedSessionCookie requires a cookie deletion that keeps the
// security attributes of the cookie it replaces.
func assertClearedSessionCookie(t *testing.T, cookies []*http.Cookie) {
	t.Helper()
	for _, cookie := range cookies {
		if cookie.Name != managementSessionCookie {
			continue
		}
		if cookie.Value != "" || cookie.MaxAge >= 0 {
			t.Fatalf("cookie was not cleared: %#v", cookie)
		}
		if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
			t.Fatalf("cleared cookie lost security attributes: %#v", cookie)
		}
		return
	}
	t.Fatalf("no session cookie in response: %#v", cookies)
}

// Logout revokes the session and clears the cookie.
func TestLogoutRevokesSession(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	request.AddCookie(&http.Cookie{Name: managementSessionCookie, Value: harness.raw})
	request.Header.Set("Origin", harness.cfg.ExternalOrigin)
	request.Header.Set("X-CSRF-Token", harness.server.OIDC.csrfToken(digestString(harness.raw)))
	recorder := httptest.NewRecorder()
	harness.server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d %s", recorder.Code, recorder.Body.String())
	}
	assertClearedSessionCookie(t, recorder.Result().Cookies())
	if code, _ := harness.get(t); code != http.StatusUnauthorized {
		t.Fatalf("session survived logout: %d", code)
	}
}

// Revoking all sessions affects only the current principal and reports a count.
func TestRevokeAllSessionsIsScopedToPrincipal(t *testing.T) {
	harness := newSessionHarness(t, newSlidingConfig(t))
	otherDigest := digestString("another-principal-session")
	other := state.BrowserSession{
		SessionDigest:    otherDigest,
		Issuer:           harness.cfg.AdminPrincipal.Issuer,
		Subject:          "someone-else",
		CSRFSecretDigest: digestString("other-csrf"),
		Capabilities:     []string{"read"},
		CreatedAt:        harness.now.Format(time.RFC3339Nano),
		ExpiresAt:        harness.now.Add(time.Hour).Format(time.RFC3339Nano),
	}
	if err := harness.store.InsertBrowserSession(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/revoke-all", nil)
	request.AddCookie(&http.Cookie{Name: managementSessionCookie, Value: harness.raw})
	request.Header.Set("Origin", harness.cfg.ExternalOrigin)
	request.Header.Set("X-CSRF-Token", harness.server.OIDC.csrfToken(digestString(harness.raw)))
	recorder := httptest.NewRecorder()
	harness.server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("revoke-all status = %d %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Revoked int64 `json:"revoked"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Revoked != 1 {
		t.Fatalf("revoked = %d, want only the caller's session", body.Revoked)
	}
	assertClearedSessionCookie(t, recorder.Result().Cookies())
	survivor, err := harness.store.GetBrowserSession(context.Background(), otherDigest)
	if err != nil || survivor == nil || survivor.RevokedAt != nil {
		t.Fatalf("other principal session was revoked: %#v err=%v", survivor, err)
	}
}
