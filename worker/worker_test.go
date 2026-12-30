package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type handlerTransport struct {
	handler http.Handler
}

func (transport handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	transport.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestRegisterAndHeartbeat(t *testing.T) {
	const expectedID = "f4af669f-f14e-4f49-977b-1b4f347efeb0"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /workers/register", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(workerMessage{WorkerID: expectedID})
	})
	mux.HandleFunc("POST /workers/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		var message workerMessage
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil || message.WorkerID != expectedID {
			http.Error(w, "invalid worker", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	client := &http.Client{Transport: handlerTransport{handler: mux}}

	id, err := register(client, "http://manager")
	if err != nil || id != expectedID {
		t.Fatalf("registration returned worker %s, error %v", id, err)
	}
	if err := heartbeat(client, "http://manager", id); err != nil {
		t.Fatal(err)
	}
}
