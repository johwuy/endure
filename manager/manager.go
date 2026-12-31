package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

const defaultHeartbeatTimeout = 30 * time.Second

type workerMessage struct {
	WorkerID pgtype.UUID `json:"worker_id"`
}

type heartbeatRequest struct {
	WorkerID pgtype.UUID  `json:"worker_id"`
	RunID    *pgtype.UUID `json:"run_id,omitempty"`
}

type heartbeatResponse struct {
	OwnsRun bool `json:"owns_run"`
}

type workResponse struct {
	RunID pgtype.UUID `json:"run_id"`
}

type completionRequest struct {
	WorkerID pgtype.UUID `json:"worker_id"`
	RunID    pgtype.UUID `json:"run_id"`
}

func newHandler(db *pgxpool.Pool, heartbeatTimeout time.Duration) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /workers/register", func(w http.ResponseWriter, r *http.Request) {
		var worker workerMessage
		err := db.QueryRow(r.Context(), `
			INSERT INTO workers DEFAULT VALUES
			RETURNING worker_id
		`).Scan(&worker.WorkerID)
		if err != nil {
			log.Printf("register worker: %v", err)
			http.Error(w, "could not register worker", http.StatusInternalServerError)
			return
		}

		log.Printf("registered worker %s", worker.WorkerID)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(worker)
	})

	mux.HandleFunc("POST /workers/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		var heartbeat heartbeatRequest
		if err := json.NewDecoder(r.Body).Decode(&heartbeat); err != nil {
			http.Error(w, "expected a worker_id UUID and optional run_id UUID", http.StatusBadRequest)
			return
		}
		if !heartbeat.WorkerID.Valid {
			http.Error(w, "valid worker_id required", http.StatusBadRequest)
			return
		}

		response, err := recordHeartbeat(r.Context(), db, heartbeat)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "worker not found", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("update heartbeat: %v", err)
			http.Error(w, "could not update heartbeat", http.StatusInternalServerError)
			return
		}

		log.Printf("received heartbeat from worker %s", heartbeat.WorkerID)
		if heartbeat.RunID == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
	})

	mux.HandleFunc("POST /workers/request-work", func(w http.ResponseWriter, r *http.Request) {
		var worker workerMessage
		if err := json.NewDecoder(r.Body).Decode(&worker); err != nil || !worker.WorkerID.Valid {
			http.Error(w, "valid worker_id required", http.StatusBadRequest)
			return
		}

		work, err := requestWork(r.Context(), db, worker.WorkerID, heartbeatTimeout)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "worker not found", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("request work: %v", err)
			http.Error(w, "could not assign work", http.StatusInternalServerError)
			return
		}
		if !work.RunID.Valid {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(work)
	})

	mux.HandleFunc("POST /workers/complete-run", func(w http.ResponseWriter, r *http.Request) {
		var completion completionRequest
		if err := json.NewDecoder(r.Body).Decode(&completion); err != nil || !completion.WorkerID.Valid || !completion.RunID.Valid {
			http.Error(w, "valid worker_id and run_id required", http.StatusBadRequest)
			return
		}

		completed, err := completeRun(r.Context(), db, completion)
		if err != nil {
			log.Printf("complete run: %v", err)
			http.Error(w, "could not complete run", http.StatusInternalServerError)
			return
		}
		if !completed {
			http.Error(w, "run is not assigned to this worker", http.StatusConflict)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}

func completeRun(ctx context.Context, db *pgxpool.Pool, completion completionRequest) (bool, error) {
	result, err := db.Exec(ctx, `
		UPDATE runs
		SET status = 'completed'
		WHERE run_id = $1 AND worker_id = $2 AND status = 'assigned'
	`, completion.RunID, completion.WorkerID)
	if err != nil {
		return false, err
	}
	if result.RowsAffected() > 0 {
		return true, nil
	}

	// A retry can arrive after the first response was lost.
	var completed bool
	err = db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM runs
			WHERE run_id = $1 AND worker_id = $2 AND status = 'completed'
		)
	`, completion.RunID, completion.WorkerID).Scan(&completed)
	return completed, err
}

func recordHeartbeat(ctx context.Context, db *pgxpool.Pool, heartbeat heartbeatRequest) (heartbeatResponse, error) {
	var response heartbeatResponse
	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		result, err := tx.Exec(ctx, `
			UPDATE workers
			SET last_heartbeat = clock_timestamp()
			WHERE worker_id = $1
		`, heartbeat.WorkerID)
		if err != nil {
			return err
		}
		if result.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		if heartbeat.RunID == nil {
			return nil
		}

		// Read in a separate statement so a handoff that held the worker lock
		// and committed while the heartbeat was waiting is visible here.
		return tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM runs
				WHERE run_id = $1 AND worker_id = $2 AND status = 'assigned'
			)
		`, *heartbeat.RunID, heartbeat.WorkerID).Scan(&response.OwnsRun)
	})
	return response, err
}

func requestWork(ctx context.Context, db *pgxpool.Pool, workerID pgtype.UUID, heartbeatTimeout time.Duration) (workResponse, error) {
	var work workResponse
	tx, err := db.Begin(ctx)
	if err != nil {
		return work, err
	}
	defer tx.Rollback(ctx)

	// Serialize requests from the same worker so retries return the existing assignment.
	var workerExists bool
	if err := tx.QueryRow(ctx, `
		SELECT TRUE FROM workers WHERE worker_id = $1 FOR NO KEY UPDATE
	`, workerID).Scan(&workerExists); err != nil {
		return work, err
	}

	err = tx.QueryRow(ctx, `
		SELECT run_id FROM runs
		WHERE worker_id = $1 AND status = 'assigned'
		ORDER BY assigned_at, run_id
		LIMIT 1
	`, workerID).Scan(&work.RunID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Lock a timed-out owner through the handoff so a concurrent heartbeat
		// either refreshes the owner first or arrives after the reassignment.
		err = tx.QueryRow(ctx, `
			UPDATE runs
			SET worker_id = $1, status = 'assigned', assigned_at = statement_timestamp()
			WHERE run_id = (
				SELECT run_id FROM runs
				WHERE status = 'pending'
				   OR (status = 'assigned' AND EXISTS (
						SELECT 1 FROM workers AS owner
						WHERE owner.worker_id = runs.worker_id
						  AND owner.last_heartbeat < statement_timestamp() - make_interval(secs => $2)
						FOR SHARE OF owner SKIP LOCKED
				   ))
				ORDER BY created_at, run_id
				LIMIT 1
				FOR UPDATE SKIP LOCKED
			)
			RETURNING run_id
		`, workerID, heartbeatTimeout.Seconds()).Scan(&work.RunID)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
	}
	if err != nil {
		return work, err
	}

	return work, tx.Commit(ctx)
}

func main() {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Fatal(err)
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}

	ctx := context.Background()
	db, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	if err := db.Ping(ctx); err != nil {
		log.Fatalf("connect to database: %v", err)
	}

	addr := os.Getenv("MANAGER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}

	heartbeatTimeout := defaultHeartbeatTimeout
	if value := os.Getenv("HEARTBEAT_TIMEOUT"); value != "" {
		heartbeatTimeout, err = time.ParseDuration(value)
		if err != nil || heartbeatTimeout <= 0 {
			log.Fatal("HEARTBEAT_TIMEOUT must be a positive duration, e.g. 30s")
		}
	}

	server := &http.Server{
		Addr:              addr,
		Handler:           newHandler(db, heartbeatTimeout),
		ReadHeaderTimeout: 5 * time.Second,
	}

	log.Printf("manager listening on %s", addr)
	log.Fatal(server.ListenAndServe())
}
