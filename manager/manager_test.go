package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

func TestWorkerEndpointsRejectInvalidBodies(t *testing.T) {
	const validID = `"00000000-0000-0000-0000-000000000000"`
	handler := newHandler(nil, defaultHeartbeatTimeout)
	type invalidBody struct {
		name string
		body string
	}
	common := []invalidBody{
		{"empty body", ""},
		{"malformed JSON", `{"worker_id":` + validID},
		{"non-object body", `[]`},
		{"missing worker ID", `{}`},
		{"null worker ID", `{"worker_id":null}`},
		{"numeric worker ID", `{"worker_id":1}`},
		{"invalid worker UUID", `{"worker_id":"invalid"}`},
	}
	invalidRunIDs := []invalidBody{
		{"boolean run ID", `{"worker_id":` + validID + `,"run_id":false}`},
		{"invalid run UUID", `{"worker_id":` + validID + `,"run_id":"invalid"}`},
	}
	completionOnly := []invalidBody{
		{"missing run ID", `{"worker_id":` + validID + `}`},
		{"null run ID", `{"worker_id":` + validID + `,"run_id":null}`},
		{"missing worker ID with valid run ID", `{"run_id":` + validID + `}`},
	}
	for _, endpoint := range []struct {
		name  string
		extra []invalidBody
	}{
		{name: "heartbeat", extra: invalidRunIDs},
		{name: "request-work"},
		{name: "complete-run", extra: append(invalidRunIDs, completionOnly...)},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			for _, test := range append(common, endpoint.extra...) {
				t.Run(test.name, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodPost, "/workers/"+endpoint.name, strings.NewReader(test.body))
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusBadRequest {
						t.Fatalf("got %d (%s), want %d for body %q", rec.Code, rec.Body, http.StatusBadRequest, test.body)
					}
				})
			}
		})
	}
}

func TestRegisterAndHeartbeat(t *testing.T) {
	config := testDatabaseConfig(t)

	ctx := context.Background()
	db, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	handler := newHandler(db, defaultHeartbeatTimeout)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/workers/register", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("registration returned %d: %s", rec.Code, rec.Body)
	}

	var worker workerMessage
	if err := json.NewDecoder(rec.Body).Decode(&worker); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(ctx, "DELETE FROM workers WHERE worker_id = $1", worker.WorkerID); err != nil {
			t.Errorf("clean up worker: %v", err)
		}
	}()

	var initial time.Time
	if err := db.QueryRow(ctx, "SELECT last_heartbeat FROM workers WHERE worker_id = $1", worker.WorkerID).Scan(&initial); err != nil {
		t.Fatal(err)
	}

	// Backdate the row so the heartbeat update is observable without sleeping.
	if _, err := db.Exec(ctx, "UPDATE workers SET last_heartbeat = NOW() - INTERVAL '1 minute' WHERE worker_id = $1", worker.WorkerID); err != nil {
		t.Fatal(err)
	}

	body, err := json.Marshal(worker)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/workers/heartbeat", strings.NewReader(string(body))))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("heartbeat returned %d: %s", rec.Code, rec.Body)
	}

	var updated time.Time
	if err := db.QueryRow(ctx, "SELECT last_heartbeat FROM workers WHERE worker_id = $1", worker.WorkerID).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if updated.Before(initial) {
		t.Fatalf("heartbeat was not refreshed: initial %v, updated %v", initial, updated)
	}
}

func testDatabaseConfig(t *testing.T) *pgxpool.Config {
	t.Helper()
	if err := godotenv.Load("../.env"); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}

	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if config.ConnConfig.Database != "endure_test" {
		t.Fatal("TEST_DATABASE_URL must point to endure_test")
	}

	return config
}

func postAndDropResponse(t *testing.T, handler http.Handler, path, payload string, wantStatus int) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Run the real handler but close the connection before forwarding its response.
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != wantStatus {
			t.Errorf("initial request generated %d, want %d", rec.Code, wantStatus)
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("drop response: %v", err)
			return
		}
		conn.Close()
	}))
	defer server.Close()

	client := server.Client()
	client.Timeout = 5 * time.Second
	resp, err := client.Post(server.URL+path, "application/json", strings.NewReader(payload))
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected connection to close without a response, got %v", err)
	}
}

func TestRequestWork(t *testing.T) {
	config := testDatabaseConfig(t)
	schema := fmt.Sprintf("request_work_test_%d", time.Now().UnixNano())
	config.ConnConfig.RuntimeParams["search_path"] = schema

	ctx := context.Background()
	db, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	}()
	if _, err := db.Exec(ctx, `
		CREATE TABLE workers (LIKE public.workers INCLUDING ALL);
		CREATE TABLE runs (LIKE public.runs INCLUDING ALL);
		ALTER TABLE runs ADD FOREIGN KEY (worker_id) REFERENCES workers(worker_id);
	`); err != nil {
		t.Fatal(err)
	}

	var runID string
	if err := db.QueryRow(ctx, `
		INSERT INTO runs (workflow_name, input) VALUES ('test', '{}') RETURNING run_id::text
	`).Scan(&runID); err != nil {
		t.Fatal(err)
	}

	handler := newHandler(db, defaultHeartbeatTimeout)
	request := func(workerID string) *httptest.ResponseRecorder {
		body := strings.NewReader(fmt.Sprintf(`{"worker_id":%q}`, workerID))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/workers/request-work", body))
		return rec
	}
	assertAssignment := func(t *testing.T, rec *httptest.ResponseRecorder, wantRunID string) {
		t.Helper()
		var work workResponse
		if err := json.NewDecoder(rec.Body).Decode(&work); err != nil || rec.Code != http.StatusOK || work.RunID.String() != wantRunID {
			t.Fatalf("expected run %s, got status %d and run %s (decode error %v)", wantRunID, rec.Code, work.RunID, err)
		}
	}
	assertOwnership := func(workerID, runID string, wantOwnership bool) {
		t.Helper()
		body := strings.NewReader(fmt.Sprintf(`{"worker_id":%q,"run_id":%q}`, workerID, runID))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/workers/heartbeat", body))
		var response struct {
			OwnsRun *bool `json:"owns_run"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); rec.Code != http.StatusOK ||
			err != nil || response.OwnsRun == nil || *response.OwnsRun != wantOwnership {
			t.Fatalf("heartbeat for worker %s and run %s: got %d %s, want owns_run=%t", workerID, runID, rec.Code, rec.Body, wantOwnership)
		}
	}
	assertCompletion := func(t *testing.T, workerID, runID string, wantStatus int) {
		t.Helper()
		body := strings.NewReader(fmt.Sprintf(`{"worker_id":%q,"run_id":%q}`, workerID, runID))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/workers/complete-run", body))
		if rec.Code != wantStatus {
			t.Fatalf("completion returned %d, want %d: %s", rec.Code, wantStatus, rec.Body)
		}
	}

	if rec := request("00000000-0000-0000-0000-000000000000"); rec.Code != http.StatusNotFound {
		t.Fatalf("unregistered worker returned %d: %s", rec.Code, rec.Body)
	}

	type claim struct {
		workerID string
		response *httptest.ResponseRecorder
	}
	var workerIDs [2]string
	for i := range workerIDs {
		if err := db.QueryRow(ctx, "INSERT INTO workers DEFAULT VALUES RETURNING worker_id::text").Scan(&workerIDs[i]); err != nil {
			t.Fatal(err)
		}
	}
	claims := make(chan claim, len(workerIDs))
	for _, workerID := range workerIDs {
		go func() { claims <- claim{workerID: workerID, response: request(workerID)} }()
	}

	first, second := <-claims, <-claims
	if first.response.Code == http.StatusNoContent {
		first, second = second, first
	}
	if first.response.Code != http.StatusOK || second.response.Code != http.StatusNoContent {
		t.Fatalf("expected one assignment and one empty result, got %d and %d", first.response.Code, second.response.Code)
	}
	assertAssignment(t, first.response, runID)
	assertAssignment(t, request(first.workerID), runID)
	assertOwnership(first.workerID, runID, true)
	assertOwnership(second.workerID, "00000000-0000-0000-0000-000000000000", false)
	var owner, status string
	var assignedAt time.Time
	if err := db.QueryRow(ctx, "SELECT worker_id::text, status, assigned_at FROM runs").Scan(&owner, &status, &assignedAt); err != nil {
		t.Fatal(err)
	}
	if owner != first.workerID || status != "assigned" {
		t.Fatalf("unexpected assignment: worker %s, status %s", owner, status)
	}

	var pendingRunID string
	if err := db.QueryRow(ctx, `
		INSERT INTO runs (workflow_name, input, created_at)
		VALUES ('test', '{}', NOW() + INTERVAL '1 minute')
		RETURNING run_id::text
	`).Scan(&pendingRunID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
		UPDATE workers SET last_heartbeat = NOW() - INTERVAL '1 minute' WHERE worker_id = $1::text::uuid
	`, first.workerID); err != nil {
		t.Fatal(err)
	}

	assertAssignment(t, request(second.workerID), runID)
	assertOwnership(first.workerID, runID, false)
	assertOwnership(second.workerID, runID, true)
	assertCompletion(t, first.workerID, runID, http.StatusConflict)
	assertCompletion(t, second.workerID, pendingRunID, http.StatusConflict)
	var reassignedAt time.Time
	if err := db.QueryRow(ctx, `
		SELECT worker_id::text, assigned_at FROM runs WHERE run_id = $1::text::uuid
	`, runID).Scan(&owner, &reassignedAt); err != nil {
		t.Fatal(err)
	}
	if owner != second.workerID || !reassignedAt.After(assignedAt) {
		t.Fatalf("unexpected reassignment: worker %s, assigned at %v", owner, reassignedAt)
	}

	t.Run("retry after losing the completion response", func(t *testing.T) {
		payload := fmt.Sprintf(`{"worker_id":%q,"run_id":%q}`, second.workerID, runID)
		postAndDropResponse(t, handler, "/workers/complete-run", payload, http.StatusNoContent)
		var persistedStatus string
		if err := db.QueryRow(ctx, "SELECT status FROM runs WHERE run_id = $1::text::uuid", runID).Scan(&persistedStatus); err != nil {
			t.Fatal(err)
		}
		if persistedStatus != "completed" {
			t.Fatalf("expected completed run before retry, got status %s", persistedStatus)
		}
		assertCompletion(t, second.workerID, runID, http.StatusNoContent)
	})
	assertCompletion(t, first.workerID, runID, http.StatusConflict)
	assertOwnership(second.workerID, runID, false)

	t.Run("retry after losing the work assignment response", func(t *testing.T) {
		payload := fmt.Sprintf(`{"worker_id":%q}`, second.workerID)
		postAndDropResponse(t, handler, "/workers/request-work", payload, http.StatusOK)

		var assignedRunID string
		if err := db.QueryRow(ctx, `
			SELECT run_id::text FROM runs WHERE worker_id = $1::text::uuid AND status = 'assigned'
		`, second.workerID).Scan(&assignedRunID); err != nil {
			t.Fatal(err)
		}
		if assignedRunID != pendingRunID {
			t.Fatalf("expected persisted assignment %s before retry, got %s", pendingRunID, assignedRunID)
		}

		var otherRunID string
		if err := db.QueryRow(ctx, `
			INSERT INTO runs (workflow_name, input) VALUES ('test', '{}') RETURNING run_id::text
		`).Scan(&otherRunID); err != nil {
			t.Fatal(err)
		}
		assertAssignment(t, request(second.workerID), assignedRunID)
		var stillPending bool
		if err := db.QueryRow(ctx, `
			SELECT status = 'pending' AND worker_id IS NULL FROM runs WHERE run_id = $1::text::uuid
		`, otherRunID).Scan(&stillPending); err != nil {
			t.Fatal(err)
		}
		if !stillPending {
			t.Fatalf("retry also changed pending run %s", otherRunID)
		}
	})
}
