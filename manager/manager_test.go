package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

func TestHeartbeatRequiresWorkerID(t *testing.T) {
	handler := newHandler(nil)
	for _, body := range []string{`{}`, `{"worker_id":null}`, `{"worker_id":1}`, `{"worker_id":"invalid"}`} {
		t.Run(body, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/workers/heartbeat", strings.NewReader(body))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("got status %d, want %d", rec.Code, http.StatusBadRequest)
			}
		})
	}
}

func TestRegisterAndHeartbeat(t *testing.T) {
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

	ctx := context.Background()
	db, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// TEST_DATABASE_URL must point to a database initialized with dbmate.

	handler := newHandler(db)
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
