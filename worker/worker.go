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

func heartbeat(client *http.Client, managerURL string, workerID string) error {
	body, err := json.Marshal(workerMessage{WorkerID: workerID})
	if err != nil {
		return err
	}

	req, err := http.NewRequest(http.MethodPost, managerURL+"/workers/heartbeat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("heartbeat failed: %s", resp.Status)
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

	for range ticker.C {
		if err := heartbeat(client, managerURL, workerID); err != nil {
			log.Printf("heartbeat: %v", err)
			continue
		}
		log.Printf("heartbeat sent (worker %s)", workerID)
	}
}
