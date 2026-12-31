package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

type workerMessage struct {
	WorkerID string `json:"worker_id"`
	RunID    string `json:"run_id,omitempty"`
}

type worker struct {
	id    string
	runID string
}

func register(client *http.Client, managerURL string) (string, error) {
	req, err := http.NewRequest(http.MethodPost, managerURL+"/workers/register", nil)
	if err != nil {
		return "", err
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("registration failed: %s", resp.Status)
	}

	var worker workerMessage
	if err := json.NewDecoder(resp.Body).Decode(&worker); err != nil {
		return "", err
	}
	if worker.WorkerID == "" {
		return "", fmt.Errorf("manager returned an invalid worker_id")
	}
	return worker.WorkerID, nil
}

func heartbeat(client *http.Client, managerURL, workerID, runID string) (bool, error) {
	resp, err := postWorkerMessage(client, managerURL+"/workers/heartbeat", workerMessage{
		WorkerID: workerID,
		RunID:    runID,
	})
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if runID == "" && resp.StatusCode == http.StatusNoContent {
		return true, nil
	}
	if runID == "" || resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("unexpected status %s", resp.Status)
	}

	var ownership struct {
		OwnsRun *bool `json:"owns_run"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ownership); err != nil {
		return false, err
	}
	if ownership.OwnsRun == nil {
		return false, errors.New("manager omitted owns_run")
	}
	return *ownership.OwnsRun, nil
}

func requestWork(client *http.Client, managerURL, workerID string) (string, error) {
	resp, err := postWorkerMessage(client, managerURL+"/workers/request-work", workerMessage{WorkerID: workerID})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNoContent:
		return "", nil
	case http.StatusOK:
		var work struct {
			RunID string `json:"run_id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&work); err != nil {
			return "", err
		}
		if work.RunID == "" {
			return "", errors.New("manager omitted run_id")
		}
		return work.RunID, nil
	default:
		return "", fmt.Errorf("unexpected status %s", resp.Status)
	}
}

func postWorkerMessage(client *http.Client, url string, message workerMessage) (*http.Response, error) {
	body, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return client.Do(req)
}

func (w *worker) completeRun(client *http.Client, managerURL, runID string) error {
	if runID == "" || runID != w.runID {
		return nil
	}

	resp, err := postWorkerMessage(client, managerURL+"/workers/complete-run", workerMessage{
		WorkerID: w.id,
		RunID:    runID,
	})
	if err != nil {
		return fmt.Errorf("complete run %s: %w", runID, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNoContent:
		log.Printf("completed run %s (worker %s)", runID, w.id)
		w.runID = ""
	case http.StatusConflict:
		log.Printf("lost assignment for run %s (worker %s)", runID, w.id)
		w.runID = ""
	default:
		return fmt.Errorf("complete run %s: unexpected status %s", runID, resp.Status)
	}
	return nil
}

func (w *worker) pollWork(client *http.Client, managerURL string) error {
	ownsRun, err := heartbeat(client, managerURL, w.id, w.runID)
	if err != nil {
		return fmt.Errorf("heartbeat: %w", err)
	}
	log.Printf("heartbeat sent (worker %s)", w.id)

	if w.runID != "" {
		if ownsRun {
			return nil
		}
		log.Printf("lost assignment for run %s (worker %s)", w.runID, w.id)
		w.runID = ""
	}

	nextRunID, err := requestWork(client, managerURL, w.id)
	if err != nil {
		return fmt.Errorf("request work: %w", err)
	}
	w.runID = nextRunID
	if w.runID != "" {
		log.Printf("assigned run %s (worker %s)", w.runID, w.id)
	}
	return nil
}

func main() {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Fatal(err)
	}

	managerURL := os.Getenv("MANAGER_URL")
	if managerURL == "" {
		managerURL = "http://127.0.0.1:8080"
	}
	managerURL = strings.TrimRight(managerURL, "/")

	interval := 5 * time.Second
	if value := os.Getenv("HEARTBEAT_INTERVAL"); value != "" {
		var err error
		interval, err = time.ParseDuration(value)
		if err != nil || interval <= 0 {
			log.Fatal("HEARTBEAT_INTERVAL must be a positive duration, e.g. 5s")
		}
	}

	client := &http.Client{Timeout: 5 * time.Second}
	workerID, err := register(client, managerURL)
	if err != nil {
		log.Fatalf("register: %v", err)
	}
	log.Printf("registered as worker %s", workerID)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	w := worker{id: workerID}
	for range ticker.C {
		if err := w.pollWork(client, managerURL); err != nil {
			log.Print(err)
		}
	}
}
