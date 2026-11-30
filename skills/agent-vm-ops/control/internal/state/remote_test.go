package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type rqliteTestDescriptor struct {
	SessionID   string `json:"session_id"`
	URL         string `json:"url"`
	PID         int    `json:"pid"`
	DataDir     string `json:"data_dir"`
	CommandLine string `json:"command_line"`
}

type rqliteStatusIdentity struct {
	HTTP struct {
		BindAddr string `json:"bind_addr"`
	} `json:"http"`
	OS struct {
		PID int `json:"pid"`
	} `json:"os"`
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func installRemoteConflictTransport(store *Store, conflict func() error) func() error {
	original := store.remote.client.Transport
	base := http.DefaultTransport
	triggered := false
	var conflictErr error
	var once sync.Once
	store.remote.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodPost && request.URL.Path == "/db/execute" && request.URL.Query().Has("transaction") {
			once.Do(func() {
				triggered = true
				conflictErr = conflict()
			})
			if conflictErr != nil {
				return nil, conflictErr
			}
		}
		return base.RoundTrip(request)
	})
	return func() error {
		store.remote.client.Transport = original
		if !triggered {
			return errors.New("remote conflict transport was not triggered")
		}
		return conflictErr
	}
}

func requireSessionOwnedRQLite(t *testing.T) string {
	t.Helper()
	descriptorPath := os.Getenv("AGENT_VM_RQLITE_DESCRIPTOR")
	if descriptorPath == "" {
		t.Skip("AGENT_VM_RQLITE_DESCRIPTOR is required for the isolated rqlite integration contract")
	}
	contents, err := os.ReadFile(descriptorPath)
	if err != nil {
		t.Fatalf("read rqlite descriptor: %v", err)
	}
	var descriptor rqliteTestDescriptor
	if err := json.Unmarshal(contents, &descriptor); err != nil {
		t.Fatalf("decode rqlite descriptor: %v", err)
	}
	if descriptor.SessionID == "" || descriptor.URL == "" || descriptor.PID <= 0 || descriptor.DataDir == "" {
		t.Fatalf("rqlite descriptor is incomplete: %#v", descriptor)
	}
	expectedSession := os.Getenv("AGENT_VM_SESSION_ID")
	if expectedSession == "" {
		t.Fatal("AGENT_VM_SESSION_ID is required when an rqlite descriptor is provided")
	}
	if expectedSession != descriptor.SessionID {
		t.Fatalf("rqlite session = %q, want current session %q", descriptor.SessionID, expectedSession)
	}
	parsed, err := url.Parse(descriptor.URL)
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() == "" || parsed.Port() == "" {
		t.Fatalf("rqlite descriptor URL is invalid: %q", descriptor.URL)
	}
	switch parsed.Hostname() {
	case "127.0.0.1", "localhost", "::1":
	default:
		t.Fatalf("rqlite descriptor URL is not loopback: %q", descriptor.URL)
	}
	if !filepath.IsAbs(descriptor.DataDir) || filepath.Clean(descriptor.DataDir) == string(filepath.Separator) || !strings.HasPrefix(filepath.Clean(descriptor.DataDir), filepath.Clean(os.TempDir())+string(filepath.Separator)) {
		t.Fatalf("rqlite data directory is not session-temporary: %q", descriptor.DataDir)
	}
	if runtime.GOOS != "linux" {
		t.Skip("isolated rqlite process identity verification requires Linux /proc")
	}
	commandBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", descriptor.PID))
	if err != nil {
		t.Fatalf("read rqlite process identity: %v", err)
	}
	commandLine := strings.ReplaceAll(string(commandBytes), "\x00", " ")
	if !strings.Contains(commandLine, "rqlited") {
		t.Fatalf("descriptor PID is not rqlited: %q", commandLine)
	}
	if !strings.Contains(commandLine, descriptor.DataDir) {
		cwd, cwdErr := os.Readlink(fmt.Sprintf("/proc/%d/cwd", descriptor.PID))
		if cwdErr != nil || (cwd != descriptor.DataDir && !strings.HasPrefix(cwd, filepath.Clean(descriptor.DataDir)+string(filepath.Separator))) {
			t.Fatalf("rqlite process is not bound to descriptor data directory: command=%q cwd=%q data_dir=%q", commandLine, cwd, descriptor.DataDir)
		}
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(strings.TrimRight(descriptor.URL, "/") + "/status")
	if err != nil {
		t.Fatalf("read rqlite status identity: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("rqlite status identity HTTP status = %d", response.StatusCode)
	}
	var status rqliteStatusIdentity
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatalf("decode rqlite status identity: %v", err)
	}
	if status.OS.PID != descriptor.PID || status.HTTP.BindAddr != parsed.Host {
		t.Fatalf("rqlite status identity = pid %d bind %q, want pid %d bind %q", status.OS.PID, status.HTTP.BindAddr, descriptor.PID, parsed.Host)
	}
	return descriptor.URL
}

func TestWaitForRQLiteReadyRequiresStatusAndStrongQuery(t *testing.T) {
	var statusAttempts, queryAttempts int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/status":
			statusAttempts++
			if statusAttempts == 1 {
				writer.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = writer.Write([]byte(`{"ok":true}`))
		case "/db/query":
			queryAttempts++
			if request.URL.Query().Get("level") != "strong" || request.URL.Query().Get("q") != "SELECT 1" {
				http.Error(writer, "invalid readiness query", http.StatusBadRequest)
				return
			}
			if queryAttempts == 1 {
				writer.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = writer.Write([]byte(`{"results":[{"columns":["1"],"types":["integer"],"values":[[1]]}]}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := waitForRQLiteReady(ctx, endpoint, server.Client()); err != nil {
		t.Fatalf("waitForRQLiteReady() error = %v", err)
	}
	if statusAttempts < 2 || queryAttempts < 2 {
		t.Fatalf("readiness attempts = status %d query %d, want retries for both probes", statusAttempts, queryAttempts)
	}
}

func TestRemoteMigrationPreservesStateAndSerializesConcurrentOperations(t *testing.T) {
	rqliteURL := requireSessionOwnedRQLite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	runID := randomHex(6)
	sessionID := "migration-session-" + runID
	taskID := "migration-task-" + runID
	operationID := "migration-operation-" + runID
	managementOperationID := "migration-management-operation-" + runID
	instanceName := "agent-vm-migration-task-" + runID
	t.Log("creating SQLite source")
	sourcePath := filepath.Join(t.TempDir(), "state.sqlite3")
	source, err := OpenForTest(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := source.NextGeneration(ctx, sessionID)
	if err != nil {
		source.Close()
		t.Fatal(err)
	}
	if err := source.InsertTask(ctx, Task{
		TaskID:                  taskID,
		SessionID:               sessionID,
		Generation:              generation,
		State:                   "active",
		InstanceName:            instanceName,
		CreatedAt:               "2026-10-29T00:00:00Z",
		UpdatedAt:               "2026-10-29T00:00:00Z",
		ImageFingerprint:        strings.Repeat("a", 64),
		ResourcesJSON:           "{}",
		ResourceReservationJSON: "{}",
	}); err != nil {
		source.Close()
		t.Fatal(err)
	}
	if err := source.SeedLegacyImage(ctx, strings.Repeat("a", 64)); err != nil {
		source.Close()
		t.Fatal(err)
	}
	if _, err := source.ClaimOperation(ctx, operationID, "acquire", &sessionID, &generation, map[string]any{"outcome": "success"}); err != nil {
		source.Close()
		t.Fatal(err)
	}
	if err := source.Audit(ctx, "acquire", taskID, sessionID, "success", &generation, map[string]any{"actor": "legacy_unknown"}); err != nil {
		source.Close()
		t.Fatal(err)
	}
	if _, err := source.ClaimManagementOperation(ctx, ManagementOperation{
		OperationID: managementOperationID,
		Action:      "image-import",
		TargetKind:  "image",
		TargetID:    "migration-image",
		Actor:       "migration-test",
		Reason:      "exercise migration fence",
		Phase:       "queued",
		Status:      "queued",
		Request:     map[string]any{"fingerprint": strings.Repeat("a", 64)},
		CreatedAt:   "2026-10-29T00:00:00Z",
		UpdatedAt:   "2026-10-29T00:00:00Z",
	}); err != nil {
		source.Close()
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	if err := migrateSQLiteToRQLite(ctx, sourcePath, rqliteURL, nil, SQLiteMigrationGate{
		StateWriteFenced:    true,
		WorkersQuiescent:    true,
		SQLiteWritersClosed: true,
	}); err == nil {
		t.Fatal("migration with a queued management operation succeeded")
	}
	source, err = OpenForTest(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.UpdateManagementOperation(ctx, managementOperationID, func(value *ManagementOperation) error {
		value.Phase = "completed"
		value.Status = "succeeded"
		value.Result = map[string]any{"outcome": "success"}
		value.UpdatedAt = "2026-10-29T00:00:01Z"
		return nil
	}); err != nil {
		source.Close()
		t.Fatal(err)
	}
	expectedEpoch, err := source.StateEpoch(ctx)
	if err != nil {
		source.Close()
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	if err := migrateSQLiteToRQLite(ctx, sourcePath, rqliteURL, nil, SQLiteMigrationGate{}); err == nil {
		t.Fatal("migration without all fence proofs succeeded")
	}
	if err := migrateSQLiteToRQLite(ctx, sourcePath, rqliteURL, nil, SQLiteMigrationGate{
		StateWriteFenced:    true,
		WorkersQuiescent:    true,
		SQLiteWritersClosed: true,
	}); err != nil {
		t.Fatal(err)
	}
	t.Log("migration complete")

	first, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	t.Log("first remote store open")
	second, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	t.Log("second remote store open")

	gotEpoch, err := first.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotEpoch != expectedEpoch {
		t.Fatalf("state epoch changed during migration: got %q want %q", gotEpoch, expectedEpoch)
	}
	gotTask, err := second.GetTask(ctx, map[string]any{"task_id": taskID})
	if err != nil {
		t.Fatal(err)
	}
	if gotTask == nil || gotTask.Generation != generation || gotTask.SessionID != sessionID {
		t.Fatalf("migrated task = %#v", gotTask)
	}
	gotOperation, err := first.GetOperation(ctx, operationID)
	if err != nil {
		t.Fatal(err)
	}
	if gotOperation == nil || gotOperation.Response["outcome"] != "success" {
		t.Fatalf("migrated operation = %#v", gotOperation)
	}
	t.Log("migration contents verified")
	var managementErrors [2]error
	var managementWait sync.WaitGroup
	managementWait.Add(2)
	go func() {
		defer managementWait.Done()
		managementErrors[0] = first.EnsureManagementSchema(ctx)
	}()
	go func() {
		defer managementWait.Done()
		managementErrors[1] = second.EnsureManagementSchema(ctx)
	}()
	managementWait.Wait()
	for index, err := range managementErrors {
		if err != nil {
			t.Fatalf("concurrent management bootstrap %d: %v", index, err)
		}
	}
	authStateDigest := "remote-state-" + runID
	if err := first.InsertOIDCTransaction(ctx, OIDCTransaction{
		TransactionID: "remote-transaction-" + runID, StateDigest: authStateDigest, NonceDigest: "remote-nonce-" + runID,
		CodeVerifierSealed: "sealed", BindingCookieDigest: "remote-binding-" + runID, ClientID: "client", RedirectURI: "https://console.example/api/v1/auth/oidc/callback",
		ReturnTo:  "/operations",
		CreatedAt: "2026-10-29T00:00:00Z", ExpiresAt: "2099-10-29T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if transaction, err := second.GetOIDCTransaction(ctx, authStateDigest); err != nil || transaction == nil || transaction.ReturnTo != "/operations" {
		t.Fatalf("remote OIDC transaction=%#v err=%v", transaction, err)
	}
	if _, consumed, err := second.ConsumeOIDCTransaction(ctx, authStateDigest, "2026-10-29T00:01:00Z"); err != nil || !consumed {
		t.Fatalf("remote OIDC consume consumed=%v err=%v", consumed, err)
	}
	if _, consumed, err := first.ConsumeOIDCTransaction(ctx, authStateDigest, "2026-10-29T00:01:00Z"); err != nil || consumed {
		t.Fatalf("remote OIDC replay consumed=%v err=%v", consumed, err)
	}
	remoteToken := AgentToken{
		TokenID: "remote-token-" + runID, TokenDigest: "remote-token-digest-" + runID, OperationID: "remote-token-operation-" + runID, RequestDigest: "remote-token-request-" + runID,
		Issuer: "https://issuer.example", Subject: "admin", Scopes: []string{"agent:read"}, CreatedAt: "2026-10-29T00:00:00Z", ExpiresAt: "2099-10-29T00:00:00Z", ResourceVersion: "token:initial-" + runID, PlaintextDisclosure: "returned",
	}
	remoteOperation := ManagementOperation{
		OperationID: remoteToken.OperationID, Action: "token_create", TargetKind: "token", TargetID: remoteToken.TokenID, Actor: "https://issuer.example\x00admin", Phase: "durable_state", Status: "succeeded",
		Request: map[string]any{"_request_digest": remoteToken.RequestDigest}, Result: map[string]any{"token_metadata": map[string]any{"token_id": remoteToken.TokenID}, "plaintext_disclosure": "returned"}, CreatedAt: remoteToken.CreatedAt, UpdatedAt: remoteToken.CreatedAt,
	}
	remoteAudit := ManagementAudit{EventID: "remote-token-event-" + runID, OperationID: stringPointer(remoteToken.OperationID), Action: "token_create", Actor: remoteOperation.Actor, Target: map[string]any{"kind": "token", "id": remoteToken.TokenID}, Outcome: "succeeded", Phase: "durable_state", OccurredAt: remoteToken.CreatedAt}
	if _, _, created, err := first.ClaimAgentTokenWithOperation(ctx, remoteToken, remoteOperation, remoteAudit); err != nil || !created {
		t.Fatalf("remote Token create created=%v err=%v", created, err)
	}
	if _, replayed, created, err := second.ClaimAgentTokenWithOperation(ctx, remoteToken, remoteOperation, remoteAudit); err != nil || created || replayed == nil {
		t.Fatalf("remote Token replay token=%#v created=%v err=%v", replayed, created, err)
	}
	if token, err := second.GetAgentTokenByDigest(ctx, remoteToken.TokenDigest); err != nil || token == nil {
		t.Fatalf("remote Token read token=%#v err=%v", token, err)
	}
	first.remote.mu.Lock()
	beforeGuard, err := snapshotDB(ctx, first.remote.mirror)
	if err != nil {
		first.remote.mu.Unlock()
		t.Fatal(err)
	}
	afterGuard := beforeGuard
	metaTable := beforeGuard.Tables["meta"]
	afterMeta := metaTable
	afterMeta.Rows = make(map[string]remoteRow, len(metaTable.Rows)+1)
	for key, row := range metaTable.Rows {
		afterMeta.Rows[key] = row
	}
	guardMetaKey := "migration-guard-" + runID
	afterMeta.Rows[guardMetaKey] = remoteRow{Values: []any{guardMetaKey, "must-rollback"}}
	afterGuard.Tables = make(map[string]remoteTableSnapshot, len(beforeGuard.Tables))
	for table, snapshot := range beforeGuard.Tables {
		afterGuard.Tables[table] = snapshot
	}
	afterGuard.Tables["meta"] = afterMeta
	_, err = first.remote.applySnapshot(ctx, beforeGuard, afterGuard, "00000000000000000000000000000000", beforeGuard.Epoch)
	first.remote.mu.Unlock()
	if err == nil {
		t.Fatal("stale epoch transaction unexpectedly succeeded")
	}
	if _, exists, err := first.Meta(ctx, guardMetaKey); err != nil {
		t.Fatal(err)
	} else if exists {
		t.Fatal("stale epoch transaction left a partial row")
	}
	if _, err := first.remote.request(ctx, []remoteStatement{
		{query: "INSERT INTO meta(key, value) VALUES('remote-atomicity-test', 'first')"},
		{query: "INSERT INTO meta(key, value) VALUES('remote-atomicity-test', 'second')"},
	}, true); err == nil {
		t.Fatal("failing rqlite transaction succeeded")
	}
	if _, exists, err := first.Meta(ctx, "remote-atomicity-test"); err != nil {
		t.Fatal(err)
	} else if exists {
		t.Fatal("failing rqlite transaction left a partial meta row")
	}

	const concurrentAllocations = 8
	generations := make([]int64, concurrentAllocations)
	errorsByWorker := make([]error, concurrentAllocations)
	stores := []*Store{first, second}
	var wait sync.WaitGroup
	for index := 0; index < concurrentAllocations; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			generations[index], errorsByWorker[index] = stores[index%len(stores)].NextGeneration(ctx, "concurrent-session")
		}(index)
	}
	wait.Wait()
	t.Log("concurrent generations complete")
	for index, err := range errorsByWorker {
		if err != nil {
			t.Fatalf("concurrent generation %d: %v", index, err)
		}
	}
	sort.Slice(generations, func(left, right int) bool { return generations[left] < generations[right] })
	for index, value := range generations {
		want := int64(index + 1)
		if value != want {
			t.Fatalf("concurrent generation[%d] = %d, want %d; all=%v", index, value, want, generations)
		}
	}

	condition := TaskCondition{Generation: &generation, States: []string{"active"}}
	deleted := make(chan bool, 2)
	go func() {
		value, err := first.DeleteTaskIf(ctx, taskID, condition)
		if err != nil {
			t.Errorf("first conditional delete: %v", err)
		}
		deleted <- value
	}()
	go func() {
		value, err := second.DeleteTaskIf(ctx, taskID, condition)
		if err != nil {
			t.Errorf("second conditional delete: %v", err)
		}
		deleted <- value
	}()
	firstDelete, secondDelete := <-deleted, <-deleted
	if firstDelete == secondDelete {
		t.Fatalf("conditional deletes = %v, %v; exactly one writer should win", firstDelete, secondDelete)
	}
	t.Log("conditional deletes complete")
	lastGeneration, exists, err := first.LastGeneration(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !exists || lastGeneration != generation {
		t.Fatalf("generation tombstone = %d, %v; want %d, true", lastGeneration, exists, generation)
	}
}

func TestRemoteRequestRejectsErrorV2(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{ErrorV2: map[string]any{"code": "constraint", "message": "duplicate"}}}})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	_, err = backend.request(context.Background(), []remoteStatement{{query: "INSERT INTO tasks(task_id) VALUES('duplicate')"}}, true)
	var statementErr *remoteStatementError
	if !errors.As(err, &statementErr) {
		t.Fatalf("error_v2 response error = %v", err)
	}
	if !strings.Contains(statementErr.Message, "constraint") {
		t.Fatalf("error_v2 message = %q", statementErr.Message)
	}
}

func TestRemoteOIDCConsumptionReplaysEpochConflict(t *testing.T) {
	rqliteURL := requireSessionOwnedRQLite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	runID := randomHex(6)
	first, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := first.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}
	stateDigest := "remote-oidc-conflict-" + runID
	if err := first.InsertOIDCTransaction(ctx, OIDCTransaction{
		TransactionID: "remote-oidc-transaction-" + runID, StateDigest: stateDigest, NonceDigest: "remote-oidc-nonce-" + runID,
		CodeVerifierSealed: "sealed", BindingCookieDigest: "remote-oidc-binding-" + runID, ClientID: "client", RedirectURI: "https://console.example/api/v1/auth/oidc/callback",
		CreatedAt: "2026-10-29T00:00:00Z", ExpiresAt: "2099-10-29T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if transaction, err := first.GetOIDCTransaction(ctx, stateDigest); err != nil || transaction == nil {
		t.Fatalf("first remote OIDC transaction=%#v err=%v", transaction, err)
	}
	if transaction, err := second.GetOIDCTransaction(ctx, stateDigest); err != nil || transaction == nil {
		t.Fatalf("second remote OIDC transaction=%#v err=%v", transaction, err)
	}

	type result struct {
		consumed bool
		err      error
	}
	results := make(chan result, 2)
	for _, store := range []*Store{first, second} {
		go func(store *Store) {
			_, consumed, err := store.ConsumeOIDCTransaction(ctx, stateDigest, "2026-10-29T00:01:00Z")
			results <- result{consumed: consumed, err: err}
		}(store)
	}
	consumed := 0
	for range 2 {
		outcome := <-results
		if outcome.err != nil {
			t.Fatalf("remote OIDC consume: %v", outcome.err)
		}
		if outcome.consumed {
			consumed++
		}
	}
	if consumed != 1 {
		t.Fatalf("successful remote OIDC consumers = %d, want 1", consumed)
	}
}

func TestRemoteManagementConfirmationIsVisibleAcrossMirrorsAndSingleUse(t *testing.T) {
	rqliteURL := requireSessionOwnedRQLite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	runID := randomHex(6)
	first, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	confirmation := ManagementConfirmation{
		ConfirmationDigest: "remote-confirmation-" + runID,
		Subject:            "issuer\x00admin",
		Action:             "token_revoke",
		Target:             "token:remote-" + runID,
		TargetVersion:      "token:initial",
		ParamsDigest:       "remote-params-" + runID,
		CreatedAt:          "2026-10-31T00:00:00Z",
		ExpiresAt:          "2099-10-31T00:05:00Z",
	}
	// Warm both mirrors before the insert so the test exercises propagation of
	// the management-auth epoch rather than an initial mirror refresh.
	for index, store := range []*Store{first, second} {
		if _, err := store.StateEpoch(ctx); err != nil {
			t.Fatalf("warm mirror %d: %v", index, err)
		}
	}
	if err := first.InsertManagementConfirmation(ctx, confirmation); err != nil {
		t.Fatal(err)
	}
	consumed, err := second.ConsumeManagementConfirmation(ctx, confirmation.ConfirmationDigest, confirmation.Subject, confirmation.Action, confirmation.Target, confirmation.TargetVersion, confirmation.ParamsDigest, "2026-10-31T00:01:00Z")
	if err != nil || !consumed {
		t.Fatalf("cached second mirror consume = %v, %v", consumed, err)
	}
	replayed, err := first.ConsumeManagementConfirmation(ctx, confirmation.ConfirmationDigest, confirmation.Subject, confirmation.Action, confirmation.Target, confirmation.TargetVersion, confirmation.ParamsDigest, "2026-10-31T00:02:00Z")
	if err != nil || replayed {
		t.Fatalf("stale first mirror replay = %v, %v", replayed, err)
	}
}

func TestRemoteAuthCallbacksClearSpeculativeResultsOnEpochConflict(t *testing.T) {
	rqliteURL := requireSessionOwnedRQLite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	runID := randomHex(6)
	first, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := first.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := second.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}

	stateDigest := "remote-auth-replay-state-" + runID
	if err := first.InsertOIDCTransaction(ctx, OIDCTransaction{
		TransactionID: "remote-auth-replay-transaction-" + runID, StateDigest: stateDigest, NonceDigest: "remote-auth-replay-nonce-" + runID,
		CodeVerifierSealed: "sealed", BindingCookieDigest: "remote-auth-replay-binding-" + runID, ClientID: "client", RedirectURI: "https://console.example/api/v1/auth/oidc/callback",
		CreatedAt: "2026-10-29T00:00:00Z", ExpiresAt: "2099-10-29T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	peerConsumed := false
	finishConflict := installRemoteConflictTransport(first, func() error {
		_, peerConsumed, err = second.ConsumeOIDCTransaction(ctx, stateDigest, "2026-10-29T00:01:00Z")
		return err
	})
	_, consumed, err := first.ConsumeOIDCTransaction(ctx, stateDigest, "2026-10-29T00:01:00Z")
	if conflictErr := finishConflict(); conflictErr != nil {
		t.Fatal(conflictErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !peerConsumed || consumed {
		t.Fatalf("OIDC conflict result peer=%v first=%v, want peer=true first=false", peerConsumed, consumed)
	}

	remoteToken := AgentToken{
		TokenID: "remote-auth-replay-token-" + runID, TokenDigest: "remote-auth-replay-token-digest-" + runID, OperationID: "remote-auth-replay-token-operation-" + runID, RequestDigest: "remote-auth-replay-token-request-" + runID,
		Issuer: "https://issuer.example", Subject: "admin", Scopes: []string{"agent:read"}, CreatedAt: "2026-10-29T00:00:00Z", ExpiresAt: "2099-10-29T00:00:00Z", ResourceVersion: "token:initial-" + runID, PlaintextDisclosure: "returned",
	}
	remoteOperation := ManagementOperation{
		OperationID: remoteToken.OperationID, Action: "token_create", TargetKind: "token", TargetID: remoteToken.TokenID, Actor: "https://issuer.example\x00admin", Phase: "durable_state", Status: "succeeded",
		Request: map[string]any{"_request_digest": remoteToken.RequestDigest}, Result: map[string]any{"token_metadata": map[string]any{"token_id": remoteToken.TokenID}, "plaintext_disclosure": "returned"}, CreatedAt: remoteToken.CreatedAt, UpdatedAt: remoteToken.CreatedAt,
	}
	remoteAudit := ManagementAudit{EventID: "remote-auth-replay-token-event-" + runID, OperationID: stringPointer(remoteToken.OperationID), Action: "token_create", Actor: remoteOperation.Actor, Target: map[string]any{"kind": "token", "id": remoteToken.TokenID}, Outcome: "succeeded", Phase: "durable_state", OccurredAt: remoteToken.CreatedAt}
	peerCreated := false
	finishConflict = installRemoteConflictTransport(first, func() error {
		_, _, peerCreated, err = second.ClaimAgentTokenWithOperation(ctx, remoteToken, remoteOperation, remoteAudit)
		return err
	})
	createdOperation, createdToken, created, err := first.ClaimAgentTokenWithOperation(ctx, remoteToken, remoteOperation, remoteAudit)
	if conflictErr := finishConflict(); conflictErr != nil {
		t.Fatal(conflictErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !peerCreated || created || createdOperation == nil || createdToken == nil {
		t.Fatalf("Token create conflict operation=%#v token=%#v peer_created=%v created=%v", createdOperation, createdToken, peerCreated, created)
	}

	peerChanged := false
	finishConflict = installRemoteConflictTransport(first, func() error {
		_, peerChanged, err = second.RevokeAgentToken(ctx, remoteToken.TokenID, remoteToken.ResourceVersion, "token:revoked-"+runID, "2026-10-29T00:02:00Z")
		return err
	})
	revokedToken, changed, err := first.RevokeAgentToken(ctx, remoteToken.TokenID, remoteToken.ResourceVersion, "token:revoked-"+runID, "2026-10-29T00:02:00Z")
	if conflictErr := finishConflict(); conflictErr != nil {
		t.Fatal(conflictErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !peerChanged || changed || revokedToken == nil || revokedToken.RevokedAt == nil {
		t.Fatalf("Token revoke conflict token=%#v peer_changed=%v changed=%v", revokedToken, peerChanged, changed)
	}

	secondToken := AgentToken{
		TokenID: "remote-auth-replay-operation-token-" + runID, TokenDigest: "remote-auth-replay-operation-token-digest-" + runID, OperationID: "remote-auth-replay-operation-create-" + runID, RequestDigest: "remote-auth-replay-operation-request-" + runID,
		Issuer: "https://issuer.example", Subject: "admin", Scopes: []string{"agent:read"}, CreatedAt: "2026-10-29T00:03:00Z", ExpiresAt: "2099-10-29T00:00:00Z", ResourceVersion: "token:initial-operation-" + runID, PlaintextDisclosure: "returned",
	}
	secondCreateOperation := ManagementOperation{
		OperationID: secondToken.OperationID, Action: "token_create", TargetKind: "token", TargetID: secondToken.TokenID, Actor: remoteOperation.Actor, Phase: "durable_state", Status: "succeeded",
		Request: map[string]any{"_request_digest": secondToken.RequestDigest}, Result: map[string]any{"token_metadata": map[string]any{"token_id": secondToken.TokenID}, "plaintext_disclosure": "returned"}, CreatedAt: secondToken.CreatedAt, UpdatedAt: secondToken.CreatedAt,
	}
	secondCreateAudit := ManagementAudit{EventID: "remote-auth-replay-operation-create-event-" + runID, OperationID: stringPointer(secondToken.OperationID), Action: "token_create", Actor: remoteOperation.Actor, Target: map[string]any{"kind": "token", "id": secondToken.TokenID}, Outcome: "succeeded", Phase: "durable_state", OccurredAt: secondToken.CreatedAt}
	if _, _, created, err := second.ClaimAgentTokenWithOperation(ctx, secondToken, secondCreateOperation, secondCreateAudit); err != nil || !created {
		t.Fatalf("second Token create created=%v err=%v", created, err)
	}
	revokeOperation := ManagementOperation{
		OperationID: "remote-auth-replay-operation-revoke-" + runID, Action: "token_revoke", TargetKind: "token", TargetID: secondToken.TokenID, Actor: remoteOperation.Actor, Phase: "durable_state",
		Request: map[string]any{"_request_digest": "remote-auth-replay-operation-revoke-request-" + runID}, CreatedAt: "2026-10-29T00:04:00Z", UpdatedAt: "2026-10-29T00:04:00Z",
	}
	revokeAudit := ManagementAudit{EventID: "remote-auth-replay-operation-revoke-event-" + runID, OperationID: stringPointer(revokeOperation.OperationID), Action: "token_revoke", Actor: remoteOperation.Actor, Target: map[string]any{"kind": "token", "id": secondToken.TokenID}, Outcome: "succeeded", Phase: "durable_state", OccurredAt: revokeOperation.CreatedAt}
	peerChanged = false
	finishConflict = installRemoteConflictTransport(first, func() error {
		_, _, peerChanged, err = second.RevokeAgentTokenWithOperation(ctx, secondToken.TokenID, secondToken.ResourceVersion, "token:revoked-operation-"+runID, "2026-10-29T00:05:00Z", revokeOperation, revokeAudit)
		return err
	})
	revokedOperation, revokedOperationToken, changed, err := first.RevokeAgentTokenWithOperation(ctx, secondToken.TokenID, secondToken.ResourceVersion, "token:revoked-operation-"+runID, "2026-10-29T00:05:00Z", revokeOperation, revokeAudit)
	if conflictErr := finishConflict(); conflictErr != nil {
		t.Fatal(conflictErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !peerChanged || changed || revokedOperation == nil || revokedOperationToken == nil || revokedOperationToken.RevokedAt == nil {
		t.Fatalf("Token operation revoke conflict operation=%#v token=%#v peer_changed=%v changed=%v", revokedOperation, revokedOperationToken, peerChanged, changed)
	}
}

func TestRemoteManagementBootstrapAndSelectionPreserveReadEpoch(t *testing.T) {
	rqliteURL := requireSessionOwnedRQLite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}
	beforeBootstrap, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}
	afterBootstrap, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterBootstrap != beforeBootstrap {
		t.Fatalf("repeated management bootstrap changed epoch from %q to %q", beforeBootstrap, afterBootstrap)
	}
	fingerprint := strings.Repeat("d", 64)
	if err := store.InsertManagedImage(ctx, ManagedImage{Fingerprint: fingerprint, Architecture: "x86_64", InstanceType: "container", SourceKind: "local_upload", State: "available", Integrity: "passed", Suitability: "passed", DefaultCompatibility: "none"}); err != nil {
		t.Fatal(err)
	}
	beforeSelection, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	selectionVersion, err := store.ImageSelectionVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	selectedVersion, err := store.SelectManagedImage(ctx, fingerprint, selectionVersion)
	if err != nil {
		t.Fatal(err)
	}
	if selectedVersion == selectionVersion {
		t.Fatalf("image selection version did not advance from %q", selectionVersion)
	}
	// A replacement whose fingerprint sorts first must release the existing unique default.
	replacement := strings.Repeat("0", 64)
	if err := store.InsertManagedImage(ctx, ManagedImage{Fingerprint: replacement, Architecture: "x86_64", InstanceType: "container", SourceKind: "local_upload", State: "available", Integrity: "passed", Suitability: "passed", DefaultCompatibility: "none"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SelectManagedImage(ctx, replacement, selectedVersion); err != nil {
		t.Fatalf("replace existing default through rqlite: %v", err)
	}
	if actual, found, err := store.CurrentDefaultImage(ctx); err != nil || !found || actual != replacement {
		t.Fatalf("replacement default = %q: %v", actual, err)
	}
	afterSelection, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterSelection == beforeSelection {
		t.Fatalf("image selection did not advance epoch %q", beforeSelection)
	}
	if err := store.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}
	afterRead, err := store.StateEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterRead != afterSelection {
		t.Fatalf("read-only management bootstrap changed selection epoch from %q to %q", afterSelection, afterRead)
	}
}

func TestRemoteSyncUsesStrongEpochFenceForCachedMirror(t *testing.T) {
	var queries int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		queries++
		if request.Method != http.MethodGet || request.URL.Path != "/db/query" {
			http.Error(writer, "unexpected request", http.StatusBadRequest)
			return
		}
		if request.URL.Query().Get("level") != "strong" {
			http.Error(writer, "epoch query was not strong", http.StatusBadRequest)
			return
		}
		query := request.URL.Query().Get("q")
		if !strings.Contains(query, "state_epoch") && !strings.Contains(query, "management_auth_epoch") {
			http.Error(writer, "query did not read a synchronization epoch", http.StatusBadRequest)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{
			Columns: []string{"value"}, Types: []string{"text"}, Values: [][]any{{"initial"}},
		}}})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client(), syncedEpoch: "initial", syncedAuthEpoch: "initial"}
	if err := backend.syncLocked(context.Background()); err != nil {
		t.Fatal(err)
	}
	if queries != 2 {
		t.Fatalf("cached sync issued %d strong epoch queries, want 2", queries)
	}
}

func TestRemoteSyncDoesNotAdvanceCacheWhenRefreshFailsAfterEpochChange(t *testing.T) {
	var queries int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		queries++
		if request.Method != http.MethodGet || request.URL.Path != "/db/query" {
			http.Error(writer, "unexpected request", http.StatusBadRequest)
			return
		}
		if strings.Contains(request.URL.Query().Get("q"), "state_epoch") {
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{
				Columns: []string{"value"}, Types: []string{"text"}, Values: [][]any{{"0123456789abcdef0123456789abcdef"}},
			}}})
			return
		}
		http.Error(writer, "schema temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client(), syncedEpoch: "initial"}
	if err := backend.syncLocked(context.Background()); err == nil {
		t.Fatal("epoch-changed refresh unexpectedly succeeded")
	}
	if backend.syncedEpoch != "initial" {
		t.Fatalf("failed refresh advanced cached epoch to %q", backend.syncedEpoch)
	}
	if queries != 2 {
		t.Fatalf("failed refresh issued %d queries, want strong epoch plus schema", queries)
	}
}

func TestRemoteQueryRejectsMalformedResultShape(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		results []remoteResult
	}{
		{name: "empty", results: nil},
		{name: "missing fields", results: []remoteResult{{}}},
		{name: "multiple", results: []remoteResult{{}, {}}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(writer).Encode(remoteResponse{Results: testCase.results})
			}))
			defer server.Close()
			parsed, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			backend := &remoteBackend{base: parsed, client: server.Client()}
			if _, err := backend.query(context.Background(), "SELECT 1"); err == nil {
				t.Fatal("malformed query response was accepted")
			}
		})
	}
}

func TestRemoteQueryAcceptsEmptyResultWithoutValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"results":[{"columns":["value"],"types":["text"]}]}`))
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	result, err := backend.query(context.Background(), "SELECT value FROM empty")
	if err != nil {
		t.Fatal(err)
	}
	if result.Values == nil {
		t.Fatal("empty result values were not normalized")
	}
	if len(result.Values) != 0 {
		t.Fatalf("empty result values = %#v", result.Values)
	}
}

func TestRemoteQueryRejectsNullValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"results":[{"columns":["value"],"types":["text"],"values":null}]}`))
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	if _, err := backend.query(context.Background(), "SELECT value FROM empty"); err == nil {
		t.Fatal("null query values were accepted")
	}
}

func TestRemoteQueryPreservesLargeIntegerValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"results":[{"columns":["value"],"types":["INTEGER"],"values":[[9007199254740993]]}]}`))
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	result, err := backend.query(context.Background(), "SELECT value FROM large_values")
	if err != nil {
		t.Fatal(err)
	}
	number, ok := result.Values[0][0].(json.Number)
	if !ok || number.String() != "9007199254740993" {
		t.Fatalf("large integer value = %#v (%T)", result.Values[0][0], result.Values[0][0])
	}
	normalized, ok := normalizeRemoteValue(number, "INTEGER").(int64)
	if !ok || normalized != 9007199254740993 {
		t.Fatalf("normalized large integer = %#v (%T)", normalizeRemoteValue(number, "INTEGER"), normalizeRemoteValue(number, "INTEGER"))
	}
}

func TestRemoteQueryRejectsTopLevelError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Error: "query failed"})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	if _, err := backend.query(context.Background(), "SELECT 1"); err == nil || !strings.Contains(err.Error(), "query failed") {
		t.Fatalf("top-level query error = %v", err)
	}
}

func TestRemoteResponseRejectsEmptyErrorWithErrorV2(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"error":"","error_v2":{"message":"query failed"},"results":[{"columns":["value"],"types":["text"],"values":[["ok"]]}]}`))
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	if _, err := backend.query(context.Background(), "SELECT 1"); err == nil || !strings.Contains(err.Error(), "error_v2") {
		t.Fatalf("empty top-level error with error_v2 = %v", err)
	}
}

func TestRemoteResponseRejectsTrailingJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"results":[{"columns":["value"],"types":["text"],"values":[["ok"]]}]}{"error":"trailing"}`))
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	if _, err := backend.query(context.Background(), "SELECT 1"); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("trailing JSON response = %v", err)
	}
}

func TestRemoteRequestClassifiesPartialEpochRollback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{
			{RowsAffected: 0},
			{Error: "NOT NULL constraint failed: meta.value"},
		}})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	_, err = backend.request(context.Background(), []remoteStatement{
		{query: "INSERT INTO meta(key, value) SELECT ?, ? WHERE 0"},
		{query: "INSERT INTO meta(key, value) SELECT ?, NULL", epochGuard: true},
		{query: "UPDATE meta SET value = value"},
		{query: "INSERT INTO meta(key, value) VALUES(?, ?)"},
		{query: "DELETE FROM meta WHERE key = ?"},
	}, true)
	var statementErr *remoteStatementError
	if !errors.As(err, &statementErr) || !statementErr.EpochGuard {
		t.Fatalf("partial epoch rollback error = %#v", err)
	}
}

func TestRemoteRequestRejectsTruncatedSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{RowsAffected: 1}}})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	_, err = backend.request(context.Background(), []remoteStatement{
		{query: "INSERT INTO meta(key, value) VALUES(?, ?)"},
		{query: "DELETE FROM meta WHERE key = ?"},
	}, true)
	var statementErr *remoteStatementError
	if err == nil || errors.As(err, &statementErr) {
		t.Fatalf("truncated success error = %#v", err)
	}
}

func TestRemoteRequestRejectsExtraErrorResultAsUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{
			{RowsAffected: 1},
			{Error: "unexpected extra result"},
		}})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	_, err = backend.request(context.Background(), []remoteStatement{{query: "INSERT INTO meta(key, value) VALUES(?, ?)"}}, true)
	var statementErr *remoteStatementError
	if err == nil || errors.As(err, &statementErr) {
		t.Fatalf("extra result error = %#v", err)
	}
}

func TestRemoteRequestLostResponseIsNotRetried(t *testing.T) {
	var posts int
	var postsMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		postsMu.Lock()
		posts++
		postsMu.Unlock()
		hijacker, ok := writer.(http.Hijacker)
		if !ok {
			t.Fatalf("test server does not support hijacking")
		}
		connection, _, err := hijacker.Hijack()
		if err != nil {
			t.Fatalf("hijack response: %v", err)
		}
		_ = connection.Close()
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	_, err = backend.request(context.Background(), []remoteStatement{{query: "SELECT 1"}}, true)
	if err == nil {
		t.Fatal("lost response unexpectedly succeeded")
	}
	var statementErr *remoteStatementError
	if errors.As(err, &statementErr) {
		t.Fatalf("lost response was classified as statement failure: %v", err)
	}
	postsMu.Lock()
	defer postsMu.Unlock()
	if posts != 1 {
		t.Fatalf("lost response request count = %d, want 1", posts)
	}
}

func TestRemoteEpochRejectsMalformedValue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{
			Columns: []string{"value"},
			Types:   []string{"text"},
			Values:  [][]any{{"not-an-epoch"}},
		}}})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	_, err = backend.remoteEpoch(context.Background())
	var epochErr *StateEpochError
	if !errors.As(err, &epochErr) {
		t.Fatalf("malformed epoch error = %v", err)
	}
}

func TestSQLiteReadOnlyURIOverridesWritableMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "readonly.sqlite3")
	store, err := OpenForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := openSQLiteReadOnly("file:" + path + "?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE write_probe(value TEXT)"); err == nil {
		t.Fatal("read-only SQLite source accepted a write")
	}
}

func TestSnapshotSQLiteCreatesAProtectedConsistentCopy(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "source.sqlite3")
	destinationPath := filepath.Join(t.TempDir(), "migration", "snapshot.sqlite3")
	source, err := OpenForTest(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := SnapshotSQLite(context.Background(), sourcePath, destinationPath); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode = %o, want 600", info.Mode().Perm())
	}
	copy, err := openSQLiteReadOnly(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	if err := requireSQLiteSchema(context.Background(), copy); err != nil {
		t.Fatalf("snapshot schema = %v", err)
	}
}

func TestMigrationTargetPreflightDoesNotWrite(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "source.sqlite3")
	source, err := OpenForTest(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	var posts int
	var postsMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			postsMu.Lock()
			posts++
			postsMu.Unlock()
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{
			Columns: []string{"type", "name", "sql"},
			Values:  [][]any{{"table", "unexpected", "CREATE TABLE unexpected(value TEXT)"}},
		}}})
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := migrateSQLiteToRQLite(ctx, sourcePath, server.URL, nil, SQLiteMigrationGate{
		StateWriteFenced:    true,
		WorkersQuiescent:    true,
		SQLiteWritersClosed: true,
	}); err == nil {
		t.Fatal("migration accepted a non-canonical target")
	}
	postsMu.Lock()
	defer postsMu.Unlock()
	if posts != 0 {
		t.Fatalf("target preflight issued %d write requests", posts)
	}
}

func TestVerifyMigrationTargetDoesNotInitializeMissingEpochs(t *testing.T) {
	canonical, err := canonicalCoreSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	objects := make([]remoteSchemaObject, 0, len(canonical))
	for _, object := range canonical {
		objects = append(objects, object)
	}
	var posts int
	var postsMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			postsMu.Lock()
			posts++
			postsMu.Unlock()
		}
		query := request.URL.Query().Get("q")
		writer.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(query, "SELECT type, name, sql FROM sqlite_master") {
			values := make([][]any, 0, len(objects))
			for _, object := range objects {
				values = append(values, []any{object.Type, object.Name, object.SQL})
			}
			_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{
				Columns: []string{"type", "name", "sql"},
				Types:   []string{"text", "text", "text"},
				Values:  values,
			}}})
			return
		}
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{
			Columns: []string{"value"},
			Types:   []string{"text"},
			Values:  [][]any{},
		}}})
	}))
	defer server.Close()

	err = VerifySQLiteMigrationTarget(context.Background(), server.URL, "", strings.Repeat("a", 64))
	if err == nil {
		t.Fatal("missing rqlite epoch was accepted")
	}
	postsMu.Lock()
	defer postsMu.Unlock()
	if posts != 0 {
		t.Fatalf("read-only target verification issued %d write requests", posts)
	}
}

func TestMigrationRejectsMalformedTargetQueryWithoutWrite(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "source.sqlite3")
	source, err := OpenForTest(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	var posts int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			posts++
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{}}})
	}))
	defer server.Close()
	if err := migrateSQLiteToRQLite(context.Background(), sourcePath, server.URL, nil, SQLiteMigrationGate{
		StateWriteFenced:    true,
		WorkersQuiescent:    true,
		SQLiteWritersClosed: true,
	}); err == nil {
		t.Fatal("malformed target query response was accepted")
	}
	if posts != 0 {
		t.Fatalf("malformed target query issued %d remote writes", posts)
	}
}

func TestMigrationAcceptsLegacyCoreSchemaFormatting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.sqlite3")
	db, err := openLegacyFixture(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := requireSQLiteSchema(context.Background(), db); err != nil {
		t.Fatalf("legacy fixture schema rejected: %v", err)
	}
}

func TestLegacyMigrationSnapshotSynthesizesInitialEpoch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.sqlite3")
	db, err := openLegacyFixture(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DELETE FROM operations WHERE operation_id = 'baseline-pending'"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := snapshotDB(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if snapshotHasStateEpoch(snapshot) {
		t.Fatal("legacy snapshot unexpectedly contained a state epoch")
	}
	if err := ensureSnapshotStateEpoch(&snapshot); err != nil {
		t.Fatal(err)
	}
	if !snapshotHasStateEpoch(snapshot) || snapshot.Epoch != "initial" {
		t.Fatalf("legacy snapshot epoch = %q, has_epoch=%v", snapshot.Epoch, snapshotHasStateEpoch(snapshot))
	}
	meta := snapshot.Tables["meta"]
	if len(meta.Rows) != 2 {
		t.Fatalf("legacy meta rows = %d, want 2", len(meta.Rows))
	}
}

func TestLegacyMigrationWithoutEpochReachesTargetPreflight(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "legacy.sqlite3")
	db, err := openLegacyFixture(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM operations WHERE operation_id = 'baseline-pending'"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var posts int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			posts++
		}
		writer.Header().Set("Content-Type", "application/json")
		if request.Method == http.MethodGet {
			_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{
				Columns: []string{"type", "name", "sql"},
				Types:   []string{"text", "text", "text"},
				Values:  [][]any{},
			}}})
			return
		}
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{}})
	}))
	defer server.Close()
	err = migrateSQLiteToRQLite(context.Background(), sourcePath, server.URL, nil, SQLiteMigrationGate{
		StateWriteFenced:    true,
		WorkersQuiescent:    true,
		SQLiteWritersClosed: true,
	})
	if err == nil || strings.Contains(err.Error(), "state epoch is missing") {
		t.Fatalf("legacy migration without epoch error = %v", err)
	}
	if posts != 1 {
		t.Fatalf("legacy migration without epoch POST count = %d, want 1", posts)
	}
}

func TestSchemaSQLNormalizationPreservesLiteralSemantics(t *testing.T) {
	canonical := "CREATE TABLE IF NOT EXISTS sample (value TEXT DEFAULT 'none')"
	if normalizeSchemaSQL(canonical) == normalizeSchemaSQL("CREATE TABLE sample (value TEXT DEFAULT 'NONE')") {
		t.Fatal("schema normalization changed a string literal")
	}
	if normalizeSchemaSQL(canonical) == normalizeSchemaSQL("CREATE TABLE sample (value TEXT DEFAULT 'IF NOT EXISTSnone')") {
		t.Fatal("schema normalization removed text inside a string literal")
	}
}

func TestRemoteOpenRejectsMalformedManagementSchemaBeforeWrite(t *testing.T) {
	canonical, err := canonicalCoreSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	values := make([][]any, 0, len(canonical)+1)
	for _, object := range canonical {
		values = append(values, []any{object.Type, object.Name, object.SQL})
	}
	values = append(values, []any{"table", "state_capabilities", "CREATE TABLE state_capabilities(incompatible TEXT)"})
	var posts int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			posts++
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{{
			Columns: []string{"type", "name", "sql"},
			Types:   []string{"text", "text", "text"},
			Values:  values,
		}}})
	}))
	defer server.Close()
	if _, err := openRemote(server.URL, false); err == nil || !strings.Contains(err.Error(), "canonical management object") {
		t.Fatalf("malformed management schema error = %v", err)
	}
	if posts != 0 {
		t.Fatalf("malformed management schema issued %d remote writes", posts)
	}
}

func TestSupportedSchemaAcceptsLegacyManagementBeforeAuthBootstrap(t *testing.T) {
	core, err := canonicalCoreSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	management, err := canonicalManagementSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	objects := make([]remoteSchemaObject, 0, len(core)+len(management))
	for _, object := range core {
		objects = append(objects, object)
	}
	for key, object := range management {
		if isAuthManagementObject(key) {
			continue
		}
		objects = append(objects, object)
	}
	if err := requireSupportedSchema(context.Background(), objects); err != nil {
		t.Fatalf("legacy management schema rejected before additive auth bootstrap: %v", err)
	}
}

func TestSupportedSchemaAcceptsDurableAuthBeforeCompanionBootstrap(t *testing.T) {
	core, err := canonicalCoreSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	management, err := canonicalManagementSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, missing := range [][]string{{"image_names"}, {"management_confirmations"}, {"oidc_transaction_return_paths"}, {"management_confirmations", "oidc_transaction_return_paths"}} {
		t.Run(strings.Join(missing, "+"), func(t *testing.T) {
			objects := make([]remoteSchemaObject, 0, len(core)+len(management))
			for _, object := range core {
				objects = append(objects, object)
			}
			for key, object := range management {
				omit := false
				for _, name := range missing {
					omit = omit || key == objectKey("table", name)
				}
				if !omit {
					objects = append(objects, object)
				}
			}
			if err := requireSupportedSchema(context.Background(), objects); err != nil {
				t.Fatalf("durable auth schema rejected before companion bootstrap: %v", err)
			}
		})
	}
}

func TestSQLiteSchemaAcceptsExtensionsAndRejectsMissingCore(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "source.sqlite3")
	source, err := OpenForTest(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	ctx := context.Background()
	if _, err := source.write.Exec(`CREATE TABLE future_values(value TEXT); INSERT INTO future_values(rowid,value) VALUES(9,'first'),(22,'second'); CREATE TABLE future_keyed(key TEXT PRIMARY KEY, value TEXT GENERATED ALWAYS AS (upper(key)) STORED) WITHOUT ROWID; INSERT INTO future_keyed(key) VALUES('hello')`); err != nil {
		t.Fatal(err)
	}
	if err := requireSQLiteSchema(ctx, source.write); err != nil {
		t.Fatal(err)
	}
	snapshot, err := snapshotDB(ctx, source.write)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Tables["future_values"].Rows) != 2 {
		t.Fatal("extension rows lost")
	}
	if _, exists := snapshot.Tables["future_values"].Rows["rowid:22"]; !exists {
		t.Fatal("rowid lost")
	}
	if len(snapshot.Tables["future_keyed"].Columns) != 1 {
		t.Fatal("generated column must not be written")
	}
	if _, err := source.write.Exec("DROP TABLE ports"); err != nil {
		t.Fatal(err)
	}
	if err := requireSQLiteSchema(ctx, source.write); err == nil {
		t.Fatal("missing core accepted")
	}
}

func TestSnapshotPreservesNullableKeysAndShadowedRowID(t *testing.T) {
	source, err := OpenForTest(filepath.Join(t.TempDir(), "source.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	_, err = source.write.Exec(`CREATE TABLE nullable_keys(k TEXT PRIMARY KEY, value TEXT); INSERT INTO nullable_keys(rowid,k,value) VALUES(9,NULL,'a'),(22,NULL,'b'); CREATE TABLE shadowed(rowid INTEGER, payload TEXT, _rowid_ TEXT GENERATED ALWAYS AS (payload) VIRTUAL); INSERT INTO shadowed(oid,rowid,payload) VALUES(12,5,'x'),(35,5,'y')`)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := snapshotDB(context.Background(), source.write)
	if err != nil {
		t.Fatal(err)
	}
	for name, alias := range map[string]string{"nullable_keys": "rowid", "shadowed": "oid"} {
		table := snapshot.Tables[name]
		if len(table.Rows) != 2 || table.RowIDName != alias {
			t.Fatalf("%s snapshot: %+v", name, table)
		}
		for _, row := range table.Rows {
			where, args := rowPredicate(table, row)
			var count int
			if err := source.write.QueryRow("SELECT count(*) FROM "+quoteIdentifier(name)+" WHERE "+where, args...).Scan(&count); err != nil || count != 1 {
				t.Fatalf("%s predicate count=%d error=%v", name, count, err)
			}
		}
	}
}

func TestMigrationRejectsPartialManagementSchemaBeforeRemoteWrite(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "source.sqlite3")
	source, err := OpenForTest(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP INDEX managed_images_one_default"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var posts int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			posts++
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{}})
	}))
	defer server.Close()
	if err := migrateSQLiteToRQLite(context.Background(), sourcePath, server.URL, nil, SQLiteMigrationGate{
		StateWriteFenced:    true,
		WorkersQuiescent:    true,
		SQLiteWritersClosed: true,
	}); err == nil || !strings.Contains(err.Error(), "missing canonical management object") {
		t.Fatalf("partial management schema error = %v", err)
	}
	if posts != 0 {
		t.Fatalf("partial management schema issued %d remote writes", posts)
	}
}

func TestApplySnapshotRequiresEpochProof(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var batch [][]any
		if err := json.NewDecoder(request.Body).Decode(&batch); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		results := make([]remoteResult, len(batch))
		for index, statement := range batch {
			results[index].RowsAffected = 1
			if len(statement) > 0 {
				query, _ := statement[0].(string)
				if strings.HasPrefix(query, "UPDATE meta SET") {
					results[index].RowsAffected = 0
				}
				if strings.Contains(query, "CASE WHEN changes() = 1") && index > 0 && results[index-1].RowsAffected == 0 {
					results[index].Error = "NOT NULL constraint failed: meta.value"
				}
			}
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: results})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	before := remoteSnapshot{Objects: map[string]remoteSchemaObject{}, Tables: map[string]remoteTableSnapshot{}, Epoch: "initial"}
	after := remoteSnapshot{
		Objects: map[string]remoteSchemaObject{
			objectKey("table", "meta"): {Type: "table", Name: "meta", SQL: "CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)"},
		},
		Tables: map[string]remoteTableSnapshot{
			"meta": {
				Name:       "meta",
				Columns:    []string{"key", "value"},
				PrimaryKey: []int{0},
				Rows: map[string]remoteRow{
					"state_epoch": {Values: []any{"state_epoch", "initial"}},
				},
			},
		},
		Epoch: "initial",
	}
	if applied, err := backend.applySnapshot(context.Background(), before, after, "initial", "initial"); err == nil || applied {
		t.Fatalf("epoch proof failure = applied=%v err=%v", applied, err)
	}
}

func TestApplySnapshotProvesEpochWhenOnlyEpochChanges(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var batch [][]any
		if err := json.NewDecoder(request.Body).Decode(&batch); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		foundEpochUpdate := false
		results := make([]remoteResult, len(batch))
		for index, statement := range batch {
			if len(statement) > 0 {
				if query, ok := statement[0].(string); ok && strings.HasPrefix(query, "UPDATE meta SET value") {
					foundEpochUpdate = true
				}
			}
			results[index].RowsAffected = 1
		}
		if !foundEpochUpdate {
			t.Errorf("epoch-only snapshot omitted guarded epoch update: %#v", batch)
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: results})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	before := remoteSnapshot{
		Objects: map[string]remoteSchemaObject{},
		Tables: map[string]remoteTableSnapshot{
			"meta": {
				Name:       "meta",
				Columns:    []string{"key", "value"},
				PrimaryKey: []int{0},
				Rows:       map[string]remoteRow{"state_epoch": {Values: []any{"state_epoch", "initial"}}},
			},
		},
		Epoch: "initial",
	}
	after := before
	after.Tables = map[string]remoteTableSnapshot{
		"meta": {
			Name:       "meta",
			Columns:    []string{"key", "value"},
			PrimaryKey: []int{0},
			Rows:       map[string]remoteRow{"state_epoch": {Values: []any{"state_epoch", "0123456789abcdef0123456789abcdef"}}},
		},
	}
	after.Epoch = "0123456789abcdef0123456789abcdef"
	applied, err := backend.applySnapshot(context.Background(), before, after, before.Epoch, after.Epoch)
	if err != nil || !applied {
		t.Fatalf("epoch-only snapshot applied=%v err=%v", applied, err)
	}
}

func TestApplySnapshotRejectsStaleRowMutation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var batch [][]any
		if err := json.NewDecoder(request.Body).Decode(&batch); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		results := make([]remoteResult, len(batch))
		for index, statement := range batch {
			results[index].RowsAffected = 1
			if len(statement) > 0 {
				if query, ok := statement[0].(string); ok && strings.HasPrefix(query, `UPDATE "tasks" SET`) {
					results[index].RowsAffected = 0
				}
				if query, ok := statement[0].(string); ok && strings.Contains(query, "CASE WHEN changes() = 1") && index > 0 && results[index-1].RowsAffected == 0 {
					results[index].Error = "NOT NULL constraint failed: meta.value"
				}
			}
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: results})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	before := remoteSnapshot{
		Objects: map[string]remoteSchemaObject{
			objectKey("table", "meta"):  {Type: "table", Name: "meta", SQL: "CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)"},
			objectKey("table", "tasks"): {Type: "table", Name: "tasks", SQL: "CREATE TABLE tasks(task_id TEXT PRIMARY KEY, state TEXT NOT NULL)"},
		},
		Tables: map[string]remoteTableSnapshot{
			"meta": {
				Name: "meta", Columns: []string{"key", "value"}, PrimaryKey: []int{0}, Rows: map[string]remoteRow{
					"state_epoch":          {Values: []any{"state_epoch", "initial"}},
					managementAuthEpochKey: {Values: []any{managementAuthEpochKey, "initial"}},
				},
			},
			"tasks": {
				Name: "tasks", Columns: []string{"task_id", "state"}, PrimaryKey: []int{0}, Rows: map[string]remoteRow{
					"task-1": {Values: []any{"task-1", "active"}},
				},
			},
		},
		Epoch: "initial", AuthEpoch: "initial",
	}
	after := before
	after.Tables = map[string]remoteTableSnapshot{
		"meta": before.Tables["meta"],
		"tasks": {
			Name: "tasks", Columns: []string{"task_id", "state"}, PrimaryKey: []int{0}, Rows: map[string]remoteRow{
				"task-1": {Values: []any{"task-1", "cached"}},
			},
		},
	}
	applied, err := backend.applySnapshot(context.Background(), before, after, before.Epoch, after.Epoch)
	if applied {
		t.Fatal("stale row mutation was applied")
	}
	var statementErr *remoteStatementError
	if !errors.As(err, &statementErr) || !statementErr.EpochGuard {
		t.Fatalf("stale row mutation error = %v", err)
	}
}

func TestRowMutationProofRollsBackEarlierBatchChanges(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "proof.sqlite3")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{
		"CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)",
		"CREATE TABLE tasks(task_id TEXT PRIMARY KEY, state TEXT NOT NULL)",
		"INSERT INTO meta(key, value) VALUES ('state_epoch', 'initial'), ('management_auth_epoch', 'initial')",
		"INSERT INTO tasks(task_id, state) VALUES ('task-1', 'active')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}

	before := remoteTableSnapshot{
		Name:       "tasks",
		Columns:    []string{"task_id", "state"},
		PrimaryKey: []int{0},
		Rows: map[string]remoteRow{
			"task-1": {Values: []any{"task-1", "active"}},
			"task-2": {Values: []any{"task-2", "active"}},
		},
	}
	after := remoteTableSnapshot{
		Name:       "tasks",
		Columns:    []string{"task_id", "state"},
		PrimaryKey: []int{0},
		Rows: map[string]remoteRow{
			"task-1": {Values: []any{"task-1", "cached"}},
			"task-2": {Values: []any{"task-2", "cached"}},
		},
	}
	var statements []remoteStatement
	if err := appendTableDiff(&statements, before, true, after, "initial", "initial"); err != nil {
		t.Fatal(err)
	}
	if len(statements) != 6 || !strings.Contains(statements[1].query, "CASE WHEN changes() = 1") || !strings.Contains(statements[4].query, "CASE WHEN changes() = 1") {
		t.Fatalf("row mutation proof statements = %#v", statements)
	}

	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var proofErr error
	for index, statement := range statements {
		if _, err := tx.ExecContext(context.Background(), statement.query, statement.args...); err != nil {
			proofErr = fmt.Errorf("statement %d: %w", index, err)
			break
		}
	}
	if proofErr == nil {
		t.Fatal("stale row proof unexpectedly succeeded")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	var taskOne, stateEpoch, authEpoch string
	var taskTwoCount int
	if err := db.QueryRow("SELECT state FROM tasks WHERE task_id = 'task-1'").Scan(&taskOne); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM tasks WHERE task_id = 'task-2'").Scan(&taskTwoCount); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM meta WHERE key = 'state_epoch'").Scan(&stateEpoch); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM meta WHERE key = 'management_auth_epoch'").Scan(&authEpoch); err != nil {
		t.Fatal(err)
	}
	if taskOne != "active" || taskTwoCount != 0 || stateEpoch != "initial" || authEpoch != "initial" {
		t.Fatalf("rolled-back state = task-1=%q task-2-count=%d state_epoch=%q auth_epoch=%q", taskOne, taskTwoCount, stateEpoch, authEpoch)
	}
}

func TestApplySnapshotAcceptsEquivalentSchemaFormatting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var batch [][]any
		if err := json.NewDecoder(request.Body).Decode(&batch); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		results := make([]remoteResult, len(batch))
		for index := range results {
			results[index].RowsAffected = 1
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(remoteResponse{Results: results})
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend := &remoteBackend{base: parsed, client: server.Client()}
	before := remoteSnapshot{
		Objects: map[string]remoteSchemaObject{
			objectKey("table", "meta"): {Type: "table", Name: "meta", SQL: "CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"},
		},
		Tables: map[string]remoteTableSnapshot{
			"meta": {
				Name:       "meta",
				Columns:    []string{"key", "value"},
				PrimaryKey: []int{0},
				Rows:       map[string]remoteRow{"state_epoch": {Values: []any{"state_epoch", "initial"}}},
			},
		},
		Epoch: "initial",
	}
	after := before
	after.Objects = map[string]remoteSchemaObject{
		objectKey("table", "meta"): {Type: "table", Name: "meta", SQL: "CREATE TABLE meta (\n  key TEXT PRIMARY KEY,\n  value TEXT NOT NULL\n)"},
	}
	applied, err := backend.applySnapshot(context.Background(), before, after, "initial", "initial")
	if err != nil || !applied {
		t.Fatalf("equivalent schema snapshot applied=%v err=%v", applied, err)
	}
}

func TestMigrationRejectsUnknownOperationStateBeforeRemoteWrite(t *testing.T) {
	testCases := []struct {
		name string
		seed func(context.Context, *Store) error
	}{
		{
			name: "operation outcome",
			seed: func(ctx context.Context, store *Store) error {
				_, err := store.ClaimOperation(ctx, "unknown-outcome", "acquire", nil, nil, map[string]any{"outcome": "mystery"})
				return err
			},
		},
		{
			name: "management status",
			seed: func(ctx context.Context, store *Store) error {
				if err := store.EnsureManagementSchema(ctx); err != nil {
					return err
				}
				_, err := store.ClaimManagementOperation(ctx, ManagementOperation{
					OperationID: "unknown-status",
					Action:      "test",
					TargetKind:  "test",
					TargetID:    "test",
					Actor:       "test",
					Reason:      "test",
					Phase:       "test",
					Status:      "mystery",
					Request:     map[string]any{},
				})
				return err
			},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.sqlite3")
			store, err := OpenForTest(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := testCase.seed(context.Background(), store); err != nil {
				store.Close()
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			var posts int
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.Method == http.MethodPost {
					posts++
				}
				writer.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(writer).Encode(remoteResponse{Results: []remoteResult{}})
			}))
			defer server.Close()
			err = migrateSQLiteToRQLite(context.Background(), path, server.URL, nil, SQLiteMigrationGate{
				StateWriteFenced:    true,
				WorkersQuiescent:    true,
				SQLiteWritersClosed: true,
			})
			if err == nil || !strings.Contains(err.Error(), "unsupported") {
				t.Fatalf("unknown state error = %v", err)
			}
			if posts != 0 {
				t.Fatalf("unknown state issued %d remote writes", posts)
			}
		})
	}
}

func TestExportedMigrationEntryFailsClosed(t *testing.T) {
	if _, err := MigrateSQLiteToRQLite(context.Background(), "source.sqlite3", "http://127.0.0.1:4001", SQLiteMigrationEvidence{}); err == nil || !strings.Contains(err.Error(), "evidence is incomplete") {
		t.Fatalf("exported migration entry error = %v", err)
	}
}

func TestRemoteDefaultImageReplacementPreservesUniqueSelection(t *testing.T) {
	for _, oldFingerprint := range []string{"a", "z"} {
		for _, inserted := range []bool{false, true} {
			t.Run(fmt.Sprintf("old-%s/insert-%t", oldFingerprint, inserted), func(t *testing.T) {
				db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "remote.sqlite3"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				for _, query := range []string{
					"CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)",
					"INSERT INTO meta VALUES ('state_epoch','initial'),('management_auth_epoch','initial')",
					"CREATE TABLE managed_images(fingerprint TEXT PRIMARY KEY, is_default INTEGER NOT NULL, revision INTEGER NOT NULL)",
					"CREATE UNIQUE INDEX managed_images_one_default ON managed_images(is_default) WHERE is_default = 1",
				} {
					if _, err := db.Exec(query); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := db.Exec("INSERT INTO managed_images VALUES (?,1,1)", oldFingerprint); err != nil {
					t.Fatal(err)
				}
				before := remoteTableSnapshot{Name: "managed_images", Columns: []string{"fingerprint", "is_default", "revision"}, PrimaryKey: []int{0}, Rows: map[string]remoteRow{oldFingerprint: {Values: []any{oldFingerprint, int64(1), int64(1)}}}}
				if !inserted {
					if _, err := db.Exec("INSERT INTO managed_images VALUES ('m',0,1)"); err != nil {
						t.Fatal(err)
					}
					before.Rows["m"] = remoteRow{Values: []any{"m", int64(0), int64(1)}}
				}
				after := remoteTableSnapshot{Name: before.Name, Columns: before.Columns, PrimaryKey: before.PrimaryKey, Rows: map[string]remoteRow{oldFingerprint: {Values: []any{oldFingerprint, int64(0), int64(2)}}, "m": {Values: []any{"m", int64(1), int64(2)}}}}
				var statements []remoteStatement
				if err := appendTableDiff(&statements, before, true, after, "initial", "initial"); err != nil {
					t.Fatal(err)
				}
				tx, err := db.BeginTx(context.Background(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				for _, statement := range statements {
					if _, err := tx.Exec(statement.query, statement.args...); err != nil {
						t.Fatalf("apply default replacement: %v", err)
					}
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				var selected string
				if err := db.QueryRow("SELECT fingerprint FROM managed_images WHERE is_default=1").Scan(&selected); err != nil || selected != "m" {
					t.Fatalf("selected %q: %v", selected, err)
				}
				var count, revision int
				if err := db.QueryRow("SELECT COUNT(*) FROM managed_images").Scan(&count); err != nil || count != 2 {
					t.Fatalf("rows %d: %v", count, err)
				}
				if err := db.QueryRow("SELECT revision FROM managed_images WHERE fingerprint=?", oldFingerprint).Scan(&revision); err != nil || revision != 2 {
					t.Fatalf("old image revision %d: %v", revision, err)
				}
			})
		}
	}
}

func TestRemoteImageNamesAndPinnedIntentAcrossMirrors(t *testing.T) {
	url := requireSessionOwnedRQLite(t)
	ctx := context.Background()
	first, err := OpenForTest(url)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := OpenForTest(url)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	suffix := randomHex(8)
	a := strings.Repeat("1", 48) + suffix
	b := strings.Repeat("2", 48) + suffix
	name := "native-" + suffix
	for _, fp := range []string{a, b} {
		if err := first.InsertManagedImage(ctx, ManagedImage{Fingerprint: fp, Architecture: "x86_64", InstanceType: "container", SourceKind: "local_upload", State: "available", Integrity: "passed", Suitability: "passed"}); err != nil {
			t.Fatal(err)
		}
	}
	version, _ := first.ImageCatalogVersion(ctx)
	if _, err := first.SetImageName(ctx, a, nil, version, "clear-a-"+suffix, "admin", ""); err != nil {
		t.Fatal(err)
	}
	version, _ = first.ImageCatalogVersion(ctx)
	if _, err := first.SetImageName(ctx, a, &name, version, "set-a-"+suffix, "admin", ""); err != nil {
		t.Fatal(err)
	}
	session := "select-" + suffix
	pending := map[string]any{"outcome": "pending", "_request": map[string]any{"image": name}}
	if _, err := second.ClaimOperation(ctx, "pin-"+suffix, "acquire", &session, nil, pending, AcquireImageSelection{}); err != nil {
		t.Fatal(err)
	}
	version, _ = first.ImageCatalogVersion(ctx)
	if _, err := first.SetImageName(ctx, b, nil, version, "clear-b-"+suffix, "admin", ""); err != nil {
		t.Fatal(err)
	}
	version, _ = first.ImageCatalogVersion(ctx)
	if _, err := first.SetImageName(ctx, b, &name, version, "rebind-"+suffix, "admin", ""); err != nil {
		t.Fatal(err)
	}
	operation, err := second.GetOperation(ctx, "pin-"+suffix)
	if err != nil || operation.Response["_image_fingerprint"] != a {
		t.Fatalf("pin: %#v %v", operation, err)
	}
	selected, err := second.ImageFingerprintForName(ctx, name)
	if err != nil || selected == nil || *selected != b {
		t.Fatalf("name: %v %v", selected, err)
	}
}

func TestRemoteExistingManagementSchemaBootstrapsImageNames(t *testing.T) {
	endpoint := requireSessionOwnedRQLite(t)
	ctx := context.Background()
	original, err := OpenForTest(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	suffix := randomHex(8)
	fp, label := strings.Repeat("e", 48)+suffix, "upgrade-"+suffix
	if err := original.InsertManagedImage(ctx, ManagedImage{Fingerprint: fp, VersionLabel: &label, Architecture: "x86_64", InstanceType: "container", SourceKind: "local_upload", State: "available", Integrity: "passed", Suitability: "passed"}); err != nil {
		t.Fatal(err)
	}
	session := "upgrade-session-" + suffix
	task := Task{TaskID: "upgrade-task-" + suffix, SessionID: session, Generation: 1, State: "cached", InstanceName: "upgrade-instance-" + suffix, CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z", ImageFingerprint: fp, ResourcesJSON: "{}", ResourceReservationJSON: "{}"}
	if err := original.InsertTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	opID := "upgrade-operation-" + suffix
	if _, err := original.ClaimOperation(ctx, opID, "acquire", &session, nil, map[string]any{"outcome": "success"}); err != nil {
		t.Fatal(err)
	}
	beforeTask, err := original.GetTask(ctx, map[string]any{"session_id": session})
	if err != nil || beforeTask == nil {
		t.Fatalf("read original task: %v", err)
	}
	beforeOperation, err := original.GetOperation(ctx, opID)
	if err != nil || beforeOperation == nil {
		t.Fatalf("read original operation: %v", err)
	}
	beforeImages, err := original.ListManagedImages(ctx, ImageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the supported pre-feature database, inside the verified session-owned test server.
	if _, err := original.remote.request(ctx, []remoteStatement{{query: "DROP TABLE image_names"}, {query: "DELETE FROM meta WHERE key='image_names_migrated'"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	// Match production startup: Open must succeed before EnsureManagementSchema runs.
	upgraded, err := Open(endpoint, false)
	if err != nil {
		t.Fatalf("open supported existing management schema: %v", err)
	}
	defer upgraded.Close()
	if err := upgraded.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}
	selected, err := upgraded.ImageFingerprintForName(ctx, label)
	if err != nil || selected == nil || *selected != fp {
		t.Fatalf("migrated name = %v: %v", selected, err)
	}
	afterTask, err := upgraded.GetTask(ctx, map[string]any{"session_id": session})
	if err != nil || afterTask == nil {
		t.Fatalf("read upgraded task: %v", err)
	}
	afterOperation, err := upgraded.GetOperation(ctx, opID)
	if err != nil || afterOperation == nil {
		t.Fatalf("read upgraded operation: %v", err)
	}
	before, _ := json.Marshal([]any{beforeTask, beforeOperation})
	after, _ := json.Marshal([]any{afterTask, afterOperation})
	if string(before) != string(after) {
		t.Fatalf("task or journal changed: before=%s after=%s", before, after)
	}
	for _, image := range beforeImages {
		current, err := upgraded.GetManagedImage(ctx, image.Fingerprint)
		if err != nil || current == nil || current.IsDefault != image.IsDefault {
			t.Fatalf("default changed for %s: %v", image.Fingerprint, err)
		}
	}
	version, err := upgraded.ImageCatalogVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := upgraded.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}
	repeated, err := upgraded.ImageCatalogVersion(ctx)
	if err != nil || repeated != version {
		t.Fatalf("migration not reentrant: %s != %s: %v", repeated, version, err)
	}
}

func TestRemoteCompatibleExtensionsAcrossEpochRefresh(t *testing.T) {
	endpoint := requireSessionOwnedRQLite(t)
	ctx := context.Background()
	old, err := OpenForTest(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	prefix := "future_" + randomHex(6)
	parent, child, events := prefix+"_zparent", prefix+"_achild", prefix+"_events"
	nullable, shadowed := prefix+"_nullable", prefix+"_shadowed"
	statements := []remoteStatement{
		{query: "CREATE TABLE " + parent + "(id TEXT PRIMARY KEY, computed TEXT GENERATED ALWAYS AS (upper(id)) STORED) WITHOUT ROWID"},
		{query: "CREATE TABLE " + child + "(id INTEGER PRIMARY KEY, parent TEXT REFERENCES " + parent + "(id))"},
		{query: "CREATE INDEX " + prefix + "_idx ON " + child + "(parent)"},
		{query: "CREATE VIEW " + prefix + "_view AS SELECT id FROM " + parent},
		{query: "CREATE TRIGGER " + prefix + "_view_insert INSTEAD OF INSERT ON " + prefix + "_view BEGIN INSERT INTO " + parent + "(id) VALUES(NEW.id); END"},
		{query: "CREATE TABLE " + events + "(message TEXT)"},
		{query: "CREATE TABLE " + nullable + "(k TEXT PRIMARY KEY, value TEXT)"},
		{query: "INSERT INTO " + nullable + "(rowid,k,value) VALUES(9,NULL,'a'),(22,NULL,'b')"},
		{query: "CREATE TABLE " + shadowed + "(rowid INTEGER, payload TEXT, _rowid_ TEXT GENERATED ALWAYS AS (payload) VIRTUAL)"},
		{query: "INSERT INTO " + shadowed + "(oid,rowid,payload) VALUES(12,5,'x'),(35,5,'y')"},
		{query: "INSERT INTO " + parent + "(id) VALUES('p')"},
		{query: "INSERT INTO " + child + "(id,parent) VALUES(1,'p')"},
		{query: "INSERT INTO " + events + "(rowid,message) VALUES(9,'first'),(22,'second')"},
		{query: "CREATE TRIGGER " + prefix + "_trigger AFTER INSERT ON " + child + " BEGIN INSERT INTO " + events + "(message) VALUES('inserted'); END"},
		{query: "UPDATE meta SET value=? WHERE key='state_epoch'", args: []any{newEpoch()}},
	}
	if _, err := old.remote.request(ctx, statements, true); err != nil {
		t.Fatal(err)
	}
	// Exercise real business writes through the store opened BEFORE the extension.
	op := "extension-" + prefix
	if _, err := old.ClaimOperation(ctx, op, "acquire", nil, nil, map[string]any{"outcome": "success"}); err != nil {
		t.Fatal(err)
	}
	if err := old.withWrite(ctx, func(tx *Tx) error {
		if _, err := tx.conn.ExecContext(ctx, "INSERT INTO "+prefix+"_view(id) VALUES('q')"); err != nil {
			return err
		}
		if _, err := tx.conn.ExecContext(ctx, "UPDATE "+nullable+" SET value='updated' WHERE rowid=22; DELETE FROM "+shadowed+" WHERE oid=12; INSERT INTO "+shadowed+"(oid,rowid,payload) VALUES(70,5,'new')"); err != nil {
			return err
		}
		if _, err := tx.conn.ExecContext(ctx, "INSERT INTO "+child+"(id,parent) VALUES(2,'p')"); err != nil {
			return err
		}
		tx.changed = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := old.remote.request(ctx, []remoteStatement{{query: "UPDATE meta SET value=? WHERE key='state_epoch'", args: []any{newEpoch()}}}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := old.ClaimOperation(ctx, op+"-after-view-refresh", "acquire", nil, nil, map[string]any{"outcome": "success"}); err != nil {
		t.Fatal(err)
	}
	fresh, err := Open(endpoint, false)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if err := fresh.withRead(ctx, func(conn *sql.Conn) error {
		var count int
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM "+events).Scan(&count); err != nil {
			return err
		}
		if count != 3 {
			return fmt.Errorf("trigger replay or data loss: got %d events", count)
		}
		var countPreserved int
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM "+nullable+" WHERE (rowid=9 AND value='a') OR (rowid=22 AND value='updated')").Scan(&countPreserved); err != nil || countPreserved != 2 {
			return fmt.Errorf("nullable PK rows lost: %d %v", countPreserved, err)
		}
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM "+shadowed+" WHERE rowid=5 AND ((oid=35 AND payload='y') OR (oid=70 AND payload='new'))").Scan(&countPreserved); err != nil || countPreserved != 2 {
			return fmt.Errorf("shadowed rowid delta incorrect: %d %v", countPreserved, err)
		}
		var computed string
		if err := conn.QueryRowContext(ctx, "SELECT computed FROM "+parent+" WHERE id='p'").Scan(&computed); err != nil {
			return err
		}
		if computed != "P" {
			return fmt.Errorf("generated value %q", computed)
		}
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM "+prefix+"_view WHERE id='q'").Scan(&countPreserved); err != nil || countPreserved != 1 {
			return fmt.Errorf("view trigger write lost or replayed: %d %v", countPreserved, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := old.withWrite(ctx, func(tx *Tx) error {
		_, err := tx.conn.ExecContext(ctx, "INSERT INTO "+child+"(id,parent) VALUES(3,'missing')")
		return err
	}); err == nil {
		t.Fatal("foreign key violation accepted")
	}
}

// TestRemoteRecycleFinishedHistoryReachesAuthority proves the retention sweep
// against a real rqlite authority, not just the local mirror: a second store
// with a freshly rebuilt mirror sees the same rows gone.
func TestRemoteRecycleFinishedHistoryReachesAuthority(t *testing.T) {
	rqliteURL := requireSessionOwnedRQLite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	runID := randomHex(6)
	old := time.Now().UTC().Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)

	first, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := first.EnsureManagementSchema(ctx); err != nil {
		t.Fatal(err)
	}
	seedOperation(t, first, "remote-history-"+runID, "remote-history-session-"+runID, old, map[string]any{"outcome": "success"})
	seedOperation(t, first, "remote-pending-"+runID, "remote-pending-session-"+runID, old, map[string]any{"outcome": "pending"})
	seedAudit(t, first, old, map[string]any{"phase": "dispatch", "run": runID})
	seedManagementOperation(t, first, "remote-management-"+runID, "succeeded", old)
	seedManagementAudit(t, first, "remote-management-audit-"+runID, "remote-management-"+runID, old)

	recycled, err := first.RecycleFinishedHistory(ctx, time.Now().UTC(), 30*24*time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The authority is shared with the other remote tests in this package, so
	// only the rows this test seeded are asserted exactly.
	if recycled.Operations < 1 || recycled.ManagementOperations < 1 || recycled.ManagementAudit < 1 {
		t.Fatalf("remote recycle = %+v, want at least the seeded finished rows", recycled)
	}

	// A fresh store rebuilds its mirror from the authority; it must observe the
	// deletion as committed state rather than a local-only change.
	second, err := OpenForTest(rqliteURL)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if operation, err := second.GetOperation(ctx, "remote-history-"+runID); err != nil || operation != nil {
		t.Fatalf("finished journal row survived in the authority: %#v %v", operation, err)
	}
	if operation, err := second.GetOperation(ctx, "remote-pending-"+runID); err != nil || operation == nil {
		t.Fatalf("pending journal row was recycled in the authority: %#v %v", operation, err)
	}
	if operation, err := second.GetManagementOperation(ctx, "remote-management-"+runID); err != nil || operation != nil {
		t.Fatalf("terminal management operation survived in the authority: %#v %v", operation, err)
	}
}
