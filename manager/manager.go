package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

type workerMessage struct {
	WorkerID pgtype.UUID `json:"worker_id"`
}

func newHandler(db *pgxpool.Pool) http.Handler {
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
		var worker workerMessage
		if err := json.NewDecoder(r.Body).Decode(&worker); err != nil || !worker.WorkerID.Valid {
			http.Error(w, "valid worker_id required", http.StatusBadRequest)
			return
		}

		result, err := db.Exec(r.Context(), `
			UPDATE workers
			SET last_heartbeat = NOW()
			WHERE worker_id = $1
		`, worker.WorkerID)
		if err != nil {
			log.Printf("update heartbeat: %v", err)
			http.Error(w, "could not update heartbeat", http.StatusInternalServerError)
			return
		}

		if result.RowsAffected() == 0 {
			http.Error(w, "worker not found", http.StatusNotFound)
			return
		}

		log.Printf("received heartbeat from worker %s", worker.WorkerID)
		w.WriteHeader(http.StatusNoContent)
	})

	return mux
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

	server := &http.Server{
		Addr:              addr,
		Handler:           newHandler(db),
		ReadHeaderTimeout: 5 * time.Second,
	}

	log.Printf("manager listening on %s", addr)
	log.Fatal(server.ListenAndServe())
}
